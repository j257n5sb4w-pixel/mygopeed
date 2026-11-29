package bt

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GopeedLab/gopeed/internal/fetcher"
)

// maxTrackerSubscriptionSize bounds one downloaded tracker list.
const maxTrackerSubscriptionSize = 2 << 20

// maxTrackerSubscribeSources bounds how many subscriptions one config may hold.
const maxTrackerSubscribeSources = 64

// maxTrackersPerTorrent caps how many trackers are attached to a single
// torrent. Every tracker runs its own announce loop, and the merged
// subscription lists reach a couple hundred entries; on a small ARM box that
// is enough UDP announce traffic to keep a core busy. DHT and PEX find peers
// just as well, so the first few dozen trackers are plenty.
const maxTrackersPerTorrent = 48

func defaultTrackerSubscribeURLs() []string {
	return []string{
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all_http.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all_https.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all_ip.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all_udp.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_all_ws.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_best.txt",
		"https://raw.githubusercontent.com/ngosang/trackerslist/master/trackers_best_ip.txt",
		"https://raw.githubusercontent.com/XIU2/TrackersListCollection/master/all.txt",
		"https://raw.githubusercontent.com/XIU2/TrackersListCollection/master/best.txt",
		"https://raw.githubusercontent.com/XIU2/TrackersListCollection/master/http.txt",
	}
}

func validTracker(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.User != nil || u.Hostname() == "" {
		return false
	}
	switch u.Scheme {
	case "udp", "http", "https", "ws", "wss":
		return true
	default:
		return false
	}
}

// uniqueTrackers removes blanks and duplicates while preserving input order.
func uniqueTrackers(groups ...[]string) []string {
	seen := make(map[string]bool)
	result := make([]string, 0)
	for _, group := range groups {
		for _, tracker := range group {
			tracker = strings.TrimSpace(tracker)
			if tracker == "" || seen[tracker] {
				continue
			}
			seen[tracker] = true
			result = append(result, tracker)
		}
	}
	return result
}

// effectiveTrackers merges the user list with the last fetched subscription
// results, so a stale subscription still contributes its cached trackers.
func (c *config) effectiveTrackers() []string {
	groups := [][]string{c.CustomTrackers}
	for _, source := range c.TrackerSubscribeURLs {
		groups = append(groups, c.State.TrackerSources[source])
	}
	return uniqueTrackers(groups...)
}

// NormalizeConfig validates incoming BT settings and drops state entries for
// subscriptions the user has removed.
func (fm *FetcherManager) NormalizeConfig(raw json.RawMessage) (any, error) {
	cfg := fm.DefaultConfig().(*config)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, cfg); err != nil {
			return nil, err
		}
		// 1.x kept a flat tracker list. Preserve it as custom trackers instead
		// of silently dropping the user's configuration on upgrade.
		var legacy struct {
			Trackers []string `json:"trackers"`
		}
		if err := json.Unmarshal(raw, &legacy); err == nil && len(legacy.Trackers) > 0 && len(cfg.CustomTrackers) == 0 {
			cfg.CustomTrackers = legacy.Trackers
		}
	}
	if cfg.ListenPort < 0 || cfg.ListenPort > 65535 {
		return nil, fmt.Errorf("invalid BT listen port: %d", cfg.ListenPort)
	}
	if cfg.SeedRatio < 0 {
		return nil, fmt.Errorf("invalid BT seed ratio: %v", cfg.SeedRatio)
	}
	if cfg.SeedTime < 0 {
		return nil, fmt.Errorf("invalid BT seed time: %d", cfg.SeedTime)
	}
	if len(cfg.TrackerSubscribeURLs) > maxTrackerSubscribeSources {
		return nil, fmt.Errorf("too many tracker subscriptions: %d", len(cfg.TrackerSubscribeURLs))
	}
	subscriptions := make([]string, 0, len(cfg.TrackerSubscribeURLs))
	for _, raw := range cfg.TrackerSubscribeURLs {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u == nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid tracker subscription URL: %s", raw)
		}
		subscriptions = append(subscriptions, raw)
	}
	cfg.TrackerSubscribeURLs = uniqueTrackers(subscriptions)
	cfg.CustomTrackers = uniqueTrackers(cfg.CustomTrackers)

	keep := make(map[string]bool, len(cfg.TrackerSubscribeURLs))
	for _, source := range cfg.TrackerSubscribeURLs {
		keep[source] = true
	}
	for source := range cfg.State.TrackerSources {
		if !keep[source] {
			delete(cfg.State.TrackerSources, source)
		}
	}
	for source := range cfg.State.TrackerSubscriptionStatuses {
		if !keep[source] {
			delete(cfg.State.TrackerSubscriptionStatuses, source)
		}
	}
	return cfg, nil
}

// CronJobs publishes the tracker subscription refresh.
func (fm *FetcherManager) CronJobs(host fetcher.ProtocolHost) []fetcher.CronJob {
	return []fetcher.CronJob{{
		Name:    "update-trackers",
		Every:   24 * time.Hour,
		Timeout: 90 * time.Second,
		Run: func(ctx context.Context, source fetcher.TriggerSource) error {
			return updateTrackers(ctx, host, source)
		},
	}}
}

func parseTrackers(data []byte) ([]string, error) {
	lines := strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n")
	trackers := make([]string, 0, len(lines))
	for _, line := range lines {
		tracker := strings.TrimSpace(line)
		if tracker == "" || !validTracker(tracker) {
			continue
		}
		trackers = append(trackers, tracker)
		if len(trackers) > 20000 {
			return nil, fmt.Errorf("too many trackers in subscription")
		}
	}
	if len(trackers) == 0 {
		return nil, fmt.Errorf("subscription contains no valid trackers")
	}
	return uniqueTrackers(trackers), nil
}

func updateTrackers(ctx context.Context, host fetcher.ProtocolHost, source fetcher.TriggerSource) error {
	snapshot, err := fetcher.ReadConfig[config](host)
	if err != nil {
		return err
	}
	if (source == fetcher.TriggerScheduled && !snapshot.AutoUpdateTrackers) || len(snapshot.TrackerSubscribeURLs) == 0 {
		return fetcher.ErrJobSkipped
	}

	urls := snapshot.TrackerSubscribeURLs
	results := make([][]string, len(urls))
	statuses := make([]trackerSubscriptionStatus, len(urls))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for index, address := range urls {
		index, address := index, address
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			status := trackerSubscriptionStatus{LastFetchTime: time.Now().UTC()}
			body, fetchErr := host.Fetch(ctx, address, maxTrackerSubscriptionSize, func(data []byte) error {
				_, err := parseTrackers(data)
				return err
			})
			if fetchErr != nil {
				statuses[index] = status
				return
			}
			trackers, parseErr := parseTrackers(body)
			if parseErr != nil {
				statuses[index] = status
				return
			}
			status.Success = true
			status.TrackerCount = len(trackers)
			results[index] = trackers
			statuses[index] = status
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}

	var effective []string
	err = fetcher.UpdateState[config, state](host, func(current *config, currentState *state) error {
		if !slices.Equal(current.TrackerSubscribeURLs, snapshot.TrackerSubscribeURLs) {
			return fetcher.ErrConfigChanged
		}
		if currentState.TrackerSources == nil {
			currentState.TrackerSources = make(map[string][]string)
		}
		if currentState.TrackerSubscriptionStatuses == nil {
			currentState.TrackerSubscriptionStatuses = make(map[string]trackerSubscriptionStatus)
		}
		for index, address := range urls {
			currentState.TrackerSubscriptionStatuses[address] = statuses[index]
			if results[index] != nil {
				currentState.TrackerSources[address] = results[index]
			}
		}
		currentState.LastTrackerUpdateTime = time.Now().UTC()
		effective = current.effectiveTrackers()
		return nil
	})
	if err != nil {
		return err
	}
	applyTrackers(effective)
	return nil
}

// applyTrackers appends newly discovered trackers to every active non-private
// torrent. Private torrents never receive external trackers. The list is capped
// like addTorrent does, otherwise a refresh would push the full merged
// subscription list onto torrents that were created with only a few.
func applyTrackers(trackers []string) {
	if len(trackers) == 0 {
		return
	}
	lock.Lock()
	defer lock.Unlock()
	if client == nil {
		return
	}
	if len(trackers) > maxTrackersPerTorrent {
		trackers = trackers[:maxTrackersPerTorrent]
	}
	announce := make([][]string, 0, len(trackers))
	for _, tracker := range trackers {
		announce = append(announce, []string{tracker})
	}
	for _, t := range client.Torrents() {
		info := t.Info()
		if info == nil || (info.Private != nil && *info.Private) {
			continue
		}
		t.AddTrackers(announce)
	}
}
