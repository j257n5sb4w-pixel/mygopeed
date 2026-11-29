package bt

import "github.com/GopeedLab/gopeed/pkg/base"

type ReqExtra struct {
	Trackers []string `json:"trackers"`
}

// StatsSnapshot is the durable part of a torrent's statistics. It stays valid
// after the task stops and is persisted by the downloader.
type StatsSnapshot struct {
	// Total seed bytes
	SeedBytes int64 `json:"seedBytes"`
	// Seed ratio
	SeedRatio float64 `json:"seedRatio"`
	// Total seed time
	SeedTime int64 `json:"seedTime"`
	// PieceMap is the verified completion bitmap. It is nil while the torrent
	// metadata or the storage verification state is still unknown.
	PieceMap *base.PieceMap `json:"pieceMap,omitempty"`
}

// StatsRuntime is the transient telemetry of a torrent. It is only meaningful
// while the fetcher is active and is never persisted.
type StatsRuntime struct {
	// health indicators of torrents, from large to small, ConnectedSeeders are also the key to the health of seed resources
	TotalPeers        int `json:"totalPeers"`
	ActivePeers       int `json:"activePeers"`
	ConnectedSeeders  int `json:"connectedSeeders"`
	ConnectedLeechers int `json:"connectedLeechers"`
	// Peers lists the currently connected peers.
	Peers []*base.PeerStats `json:"peers"`
}
