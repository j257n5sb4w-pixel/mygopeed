package fetcher

// Stats separates protocol information that remains meaningful after a task
// stops from telemetry that is valid only while the fetcher is active.
// Protocols own both payload schemas; Downloader treats them as opaque values.
type Stats struct {
	// Snapshot is durable: it stays valid after the task stops and is persisted.
	Snapshot any `json:"snapshot"`
	// Runtime is transient telemetry and only kept in memory.
	Runtime any `json:"runtime"`
}

// DownloadCounter is an optional extension for fetchers that can report how
// many payload bytes they have received without a full Progress allocation.
type DownloadCounter interface {
	ReceivedBytes() int64
}
