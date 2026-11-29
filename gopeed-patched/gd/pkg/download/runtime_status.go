package download

// RuntimeStatus reports the small, frequently changing slice of one task so a
// panel can poll it once per second instead of re-reading every task.
//
// It must never block: a task that is still resolving a magnet link holds
// task.lock for as long as resolve takes (tens of seconds), and a polling
// endpoint that waits there would stall the whole panel. The cheap counters
// live behind statusLock, which is only ever held for a few instructions; the
// per-file progress needs task.lock, so it is read opportunistically and
// skipped when the task is busy.
func (d *Downloader) RuntimeStatus(id string) (*TaskRuntimeStatus, error) {
	task := d.GetTask(id)
	if task == nil {
		return nil, ErrTaskNotFound
	}

	result := &TaskRuntimeStatus{Files: make([]FileRuntimeStatus, 0)}

	task.statusLock.Lock()
	result.Status = task.Status
	if task.Progress != nil {
		result.Used = task.Progress.Used
		result.Speed = task.Progress.Speed
		result.Downloaded = task.Progress.Downloaded
		result.UploadSpeed = task.Progress.UploadSpeed
		result.Uploaded = task.Progress.Uploaded
		result.ExtractStatus = task.Progress.ExtractStatus
		result.ExtractProgress = task.Progress.ExtractProgress
	}
	resolved := task.Meta != nil && task.Meta.Res != nil
	total := int64(0)
	var httpSize int64
	if resolved {
		total = task.Meta.Res.Size
	} else if task.Meta != nil && task.Meta.Opts != nil && task.Protocol == "http" {
		// The task is not resolved yet. HTTP size may still be known from the
		// caller-supplied option, which lets the panel show a real percentage.
		httpSize = max(0, task.Meta.Opts.Size)
	}
	task.statusLock.Unlock()

	if !resolved {
		result.Total = httpSize
		return result, nil
	}
	result.Total = total

	if !task.lock.TryLock() {
		// Busy (typically resolving). Report the counters we already have
		// rather than making the caller wait.
		return result, nil
	}
	defer task.lock.Unlock()

	if task.fetcher == nil {
		return result, nil
	}
	fileProgress := safeProgress(task)
	if fileProgress == nil {
		return result, nil
	}
	var selectedFiles []int
	if task.Meta.Opts != nil {
		selectedFiles = task.Meta.Opts.SelectFiles
	}
	resourceFiles := task.Meta.Res.Files
	for progressIndex, downloaded := range fileProgress {
		resourceIndex := progressIndex
		if progressIndex < len(selectedFiles) {
			resourceIndex = selectedFiles[progressIndex]
		}
		if resourceIndex < 0 || resourceIndex >= len(resourceFiles) {
			continue
		}
		result.Files = append(result.Files, FileRuntimeStatus{
			Index:      resourceIndex,
			Size:       resourceFiles[resourceIndex].Size,
			Downloaded: downloaded,
		})
	}
	return result, nil
}

// safeProgress calls fetcher.Progress() without letting a protocol panic take
// down the API server. BT progress walks the torrent's files and anacrolix can
// panic while the torrent is being dropped (see
// https://github.com/anacrolix/torrent/issues/972); the read-only status
// endpoint should degrade instead of crashing.
func safeProgress(task *Task) (progress []int64) {
	defer func() {
		if recover() != nil {
			progress = nil
		}
	}()
	return task.fetcher.Progress()
}
