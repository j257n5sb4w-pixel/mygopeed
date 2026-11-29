package bt

import (
	"time"

	"github.com/GopeedLab/gopeed/internal/fetcher"
)

type config struct {
	ListenPort int `json:"listenPort"`

	// State carries tracker subscription bookkeeping. It is embedded so a
	// public config update always retains the last stored section.
	fetcher.ConfigState[state]

	// SeedKeep is always keep seeding after downloading is complete, unless manually stopped.
	SeedKeep bool `json:"seedKeep"`
	// SeedRatio is the ratio of uploaded data to downloaded data to seed.
	SeedRatio float64 `json:"seedRatio"`
	// SeedTime is the time in seconds to seed after downloading is complete.
	SeedTime int64 `json:"seedTime"`

	// TrackerSubscribeURLs are tracker list subscriptions refreshed in the
	// background. CustomTrackers are always appended and never refreshed.
	TrackerSubscribeURLs []string `json:"trackerSubscribeUrls"`
	AutoUpdateTrackers   bool     `json:"autoUpdateTrackers"`
	CustomTrackers       []string `json:"customTrackers"`

	// DisableDHT and DisablePEX take effect the next time the BT client starts.
	DisableDHT bool `json:"disableDht"`
	DisablePEX bool `json:"disablePex"`
}

type state struct {
	TrackerSubscriptionStatuses map[string]trackerSubscriptionStatus `json:"trackerSubscriptionStatuses"`
	TrackerSources              map[string][]string                  `json:"trackerSources"`
	LastTrackerUpdateTime       time.Time                            `json:"lastTrackerUpdateTime"`
}

type trackerSubscriptionStatus struct {
	Success       bool      `json:"success"`
	TrackerCount  int       `json:"trackerCount"`
	LastFetchTime time.Time `json:"lastFetchTime"`
}
