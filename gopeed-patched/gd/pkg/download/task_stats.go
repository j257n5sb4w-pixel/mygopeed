package download

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/GopeedLab/gopeed/internal/fetcher"
)

// storedTaskStats keeps only the durable protocol snapshot. Runtime telemetry
// stays in memory because it is meaningless once the fetcher stops.
type storedTaskStats struct {
	Snapshot json.RawMessage `json:"snapshot"`
}

// statsSampleInterval throttles the background statistics sampling. Building a
// BT piece bitset and walking every connected peer costs milliseconds on a small
// ARM board, so doing it on every speed tick (350ms) is what pins a core with a
// handful of torrents. The speed counters still update every tick; only the
// protocol statistics are sampled on this slower cadence.
const statsSampleInterval = 5 * time.Second

// captureTaskStats samples the fetcher statistics. With live set, runtime data
// is also refreshed; without it only the persisted snapshot is touched. force
// writes to storage even when the snapshot did not change.
func (d *Downloader) captureTaskStats(task *Task, live, force bool) error {
	return d.captureTaskStatsSince(task, live, force, 0)
}

// captureTaskStatsThrottled is the background variant: it skips the sample when
// the previous one is younger than statsSampleInterval, and reuses the cached
// values in that case.
func (d *Downloader) captureTaskStatsThrottled(task *Task) error {
	return d.captureTaskStatsSince(task, true, false, statsSampleInterval)
}

func (d *Downloader) captureTaskStatsSince(task *Task, live, force bool, minInterval time.Duration) error {
	if task == nil || task.fetcher == nil || task.statsLock == nil {
		return nil
	}
	if minInterval > 0 && !task.statsSampledAt.IsZero() && time.Since(task.statsSampledAt) < minInterval {
		return nil
	}
	stats := task.fetcher.Stats()
	if stats == nil {
		return nil
	}
	task.statsSampledAt = time.Now()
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
