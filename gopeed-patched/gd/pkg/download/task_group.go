package download

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// maxTaskGroupDirSuffix bounds the directory suffix search when a group name
// already exists on disk.
const maxTaskGroupDirSuffix = 1000

var ErrTaskGroupNotFound = errors.New("task group not found")

// createTaskGroup allocates the on-disk directory and the group record of one
// batch request. name may be empty, in which case the batch timestamp is used.
func (d *Downloader) createTaskGroup(name, parentPath string) (*TaskGroup, error) {
	if parentPath == "" {
		parentPath = d.cfg.DownloadDir
	}
	baseName := name
	if baseName == "" {
		baseName = time.Now().Format("20060102-150405")
	}
	dir := filepath.Join(parentPath, baseName)
	for suffix := 1; ; suffix++ {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			break
		}
		if suffix > maxTaskGroupDirSuffix {
			return nil, fmt.Errorf("unable to allocate a task group directory for %s", baseName)
		}
		dir = filepath.Join(parentPath, fmt.Sprintf("%s (%d)", baseName, suffix))
	}

	group := &TaskGroup{
		ID:        NewTask().ID,
		Name:      filepath.Base(dir),
		Path:      dir,
		CreatedAt: time.Now(),
	}
	if err := os.MkdirAll(dir, os.ModePerm); err != nil {
		return nil, err
	}

	d.lock.Lock()
	defer d.lock.Unlock()
	if d.groups == nil {
		d.groups = make(map[string]*TaskGroup)
	}
	d.groups[group.ID] = group
	if err := d.storage.Put(bucketTaskGroup, group.ID, group); err != nil {
		delete(d.groups, group.ID)
		return nil, err
	}
	return group, nil
}

// cleanupTaskGroups drops groups that no longer own any task. forceGroups
// removes the group directory as well.
func (d *Downloader) cleanupTaskGroups(groupIDs []string, forceGroups bool) {
	if len(groupIDs) == 0 {
		return
	}
	remaining := make(map[string]bool)
	d.lock.Lock()
	for _, task := range d.tasks {
		if task.ParentID != "" {
			remaining[task.ParentID] = true
		}
	}
	d.lock.Unlock()

	for _, id := range groupIDs {
		if remaining[id] {
			continue
		}
		group := d.GetTaskGroup(id)
		if group == nil {
			continue
		}
		d.lock.Lock()
		delete(d.groups, id)
		d.lock.Unlock()
		if err := d.storage.Delete(bucketTaskGroup, id); err != nil {
			d.Logger.Warn().Err(err).Msgf("delete task group failed, group id: %s", id)
		}
		if forceGroups && group.Path != "" {
			if err := os.RemoveAll(group.Path); err != nil {
				d.Logger.Warn().Err(err).Msgf("remove task group directory failed, group id: %s", id)
			}
		}
	}
}

// GetTaskGroup returns one group by id.
func (d *Downloader) GetTaskGroup(id string) *TaskGroup {
	d.lock.Lock()
	defer d.lock.Unlock()
	return d.groups[id]
}

// GetTaskGroups returns every group ordered by creation time.
func (d *Downloader) GetTaskGroups() []*TaskGroup {
	d.lock.Lock()
	defer d.lock.Unlock()
	groups := make([]*TaskGroup, 0, len(d.groups))
	for _, group := range d.groups {
		groups = append(groups, group)
	}
	return groups
}
