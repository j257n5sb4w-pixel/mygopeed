package download

import (
	"bytes"
	"encoding/json"

	"github.com/GopeedLab/gopeed/internal/fetcher"
)

// storedTaskStats keeps only the durable protocol snapshot. Runtime telemetry
// stays in memory because it is meaningless once the fetcher stops.
type storedTaskStats struct {
	Snapshot json.RawMessage `json:"snapshot"`
}

// captureTaskStats samples the fetcher statistics. With live set, runtime data
// is also refreshed; without it only the persisted snapshot is touched. force
// writes to storage even when the snapshot did not change.
func (d *Downloader) captureTaskStats(task *Task, live, force bool) error {
	if task == nil || task.fetcher == nil || task.statsLock == nil {
		return nil
	}
	stats := task.fetcher.Stats()
	if stats == nil {
		return nil
	}
	if !live {
		stats = &fetcher.Stats{Snapshot: stats.Snapshot}
	}

	var snapshot json.RawMessage
	hasSnapshotUpdate := false
	if stats.Snapshot != nil {
		encoded, err := json.Marshal(stats.Snapshot)
		if err != nil {
			return err
		}
		if !bytes.Equal(encoded, []byte("null")) {
			snapshot = encoded
			hasSnapshotUpdate = true
		}
	}

	task.statsLock.Lock()
	if !task.statsLoaded {
		d.loadStoredTaskStatsLocked(task)
	}
	if !hasSnapshotUpdate {
		// The protocol could not determine completion right now (restoring
		// storage, verifying pieces). Keep the last trusted snapshot and only
		// refresh runtime telemetry.
		var previous json.RawMessage
		if task.stats != nil {
			previous, _ = task.stats.Snapshot.(json.RawMessage)
		}
		task.stats = &fetcher.Stats{Snapshot: previous, Runtime: stats.Runtime}
		task.statsLock.Unlock()
		return nil
	}
	task.stats = &fetcher.Stats{Snapshot: snapshot, Runtime: stats.Runtime}
	if !force && bytes.Equal(snapshot, task.statsSnapshot) {
		task.statsLock.Unlock()
		return nil
	}
	task.statsSnapshot = append(task.statsSnapshot[:0], snapshot...)
	task.statsLock.Unlock()

	return d.storage.Put(bucketTaskStats, task.ID, &storedTaskStats{Snapshot: snapshot})
}

// loadTaskStats returns the cached statistics of one task, loading the durable
// snapshot from storage the first time it is requested.
func (d *Downloader) loadTaskStats(task *Task) *fetcher.Stats {
	if task == nil || task.statsLock == nil {
		return nil
	}
	task.statsLock.Lock()
	defer task.statsLock.Unlock()
	if !task.statsLoaded {
		d.loadStoredTaskStatsLocked(task)
	}
	return task.stats
}

func (d *Downloader) loadStoredTaskStatsLocked(task *Task) {
	task.statsLoaded = true
	var stored storedTaskStats
	exist, err := d.storage.Get(bucketTaskStats, task.ID, &stored)
	if err != nil || !exist || len(stored.Snapshot) == 0 {
		return
	}
	task.stats = &fetcher.Stats{Snapshot: append(json.RawMessage(nil), stored.Snapshot...)}
	task.statsSnapshot = append([]byte(nil), stored.Snapshot...)
}
