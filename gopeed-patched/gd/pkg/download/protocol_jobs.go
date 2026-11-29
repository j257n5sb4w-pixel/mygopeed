package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/GopeedLab/gopeed/internal/fetcher"
)

var ErrProtocolJobNotFound = errors.New("protocol job not found")

var jobNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// protocolJobState is the persisted execution state of one protocol job.
type protocolJobState struct {
	LastSuccess time.Time `json:"lastSuccess"`
	Failures    int       `json:"failures"`
}

type protocolJob struct {
	protocol string
	job      fetcher.CronJob
	state    protocolJobState
}

type protocolJobRun struct {
	mu      sync.Mutex
	running bool
}

// protocolJobScheduler runs the periodic protocol jobs, one lane per job so a
// slow tracker refresh can not block the others.
type protocolJobScheduler struct {
	mu    sync.Mutex
	jobs  map[string]*protocolJob
	runs  map[string]*protocolJobRun
	ctx   context.Context
	stop  context.CancelFunc
	mngr  *Downloader
	ready bool
}

func (d *Downloader) startProtocolJobs() {
	scheduler := &protocolJobScheduler{
		jobs: make(map[string]*protocolJob),
		runs: make(map[string]*protocolJobRun),
		mngr: d,
	}
	d.protocolJobs = scheduler
	scheduler.setup()
	scheduler.start()
}

func (s *protocolJobScheduler) setup() {
	d := s.mngr
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, fm := range d.cfg.FetchManagers {
		provider, ok := fm.(fetcher.CronProvider)
		if !ok {
			continue
		}
		protocol := fm.Name()
		host := fetcher.ProtocolHost{
			Read: func(dst any) error {
				if !d.readProtocolConfig(protocol, dst) {
					return fmt.Errorf("protocol config not found: %s", protocol)
				}
				return nil
			},
			UpdateState: func(change func(config, state json.RawMessage) (any, error)) error {
				return d.updateProtocolState(protocol, change)
			},
			Fetch: d.fetchPublicResource,
		}
		for _, job := range provider.CronJobs(host) {
			key := protocol + "/" + job.Name
			if !jobNamePattern.MatchString(job.Name) || job.Every <= 0 || job.Timeout <= 0 || job.Run == nil {
				d.Logger.Warn().Msgf("ignore invalid protocol job: %s", key)
				continue
			}
			if _, exists := s.jobs[key]; exists {
				d.Logger.Warn().Msgf("duplicate protocol job: %s", key)
				continue
			}
			entry := &protocolJob{protocol: protocol, job: job}
			var stored protocolJobState
			if exist, err := d.storage.Get(bucketProtocolJobs, key, &stored); err == nil && exist {
				entry.state = stored
			}
			s.jobs[key] = entry
			s.runs[key] = &protocolJobRun{}
		}
	}
	s.ready = true
}

func (s *protocolJobScheduler) start() {
	s.ctx, s.stop = context.WithCancel(context.Background())
	s.mu.Lock()
	keys := make([]string, 0, len(s.jobs))
	for key := range s.jobs {
		keys = append(keys, key)
	}
	s.mu.Unlock()
	sort.Strings(keys)

	for _, key := range keys {
		s.mu.Lock()
		entry := s.jobs[key]
		s.mu.Unlock()
		if entry == nil {
			continue
		}
		go s.loop(key)
	}
}

func (s *protocolJobScheduler) loop(key string) {
	s.mu.Lock()
	entry := s.jobs[key]
	s.mu.Unlock()
	if entry == nil {
		return
	}
	timer := time.NewTimer(entry.job.Every)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
		}
		err := s.trigger(key, fetcher.TriggerScheduled)
		delay := entry.job.Every
		if err != nil && !errors.Is(err, fetcher.ErrJobSkipped) {
			s.mu.Lock()
			failures := entry.state.Failures
			s.mu.Unlock()
			// Exponential backoff capped at 64 minutes so a broken source does
			// not hammer the network forever.
			backoff := time.Minute * time.Duration(1<<min(max(failures-1, 0), 6))
			if backoff > 0 && backoff < delay {
				delay = backoff
			}
		}
		timer.Reset(delay)
	}
}

func (s *protocolJobScheduler) trigger(key string, source fetcher.TriggerSource) error {
	s.mu.Lock()
	entry := s.jobs[key]
	run := s.runs[key]
	s.mu.Unlock()
	if entry == nil || run == nil {
		return ErrProtocolJobNotFound
	}

	run.mu.Lock()
	if run.running {
		run.mu.Unlock()
		return fetcher.ErrJobSkipped
	}
	run.running = true
	run.mu.Unlock()
	defer func() {
		run.mu.Lock()
		run.running = false
		run.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(s.ctx, entry.job.Timeout)
	defer cancel()
	err := entry.job.Run(ctx, source)

	s.mu.Lock()
	if err == nil {
		entry.state.LastSuccess = time.Now().UTC()
		entry.state.Failures = 0
	} else if !errors.Is(err, fetcher.ErrJobSkipped) && !errors.Is(err, fetcher.ErrConfigChanged) {
		entry.state.Failures++
	}
	state := entry.state
	s.mu.Unlock()

	if saveErr := s.mngr.storage.Put(bucketProtocolJobs, key, &state); saveErr != nil {
		s.mngr.Logger.Warn().Err(saveErr).Msgf("persist protocol job state failed: %s", key)
	}
	if err != nil && !errors.Is(err, fetcher.ErrJobSkipped) && !errors.Is(err, fetcher.ErrConfigChanged) {
		s.mngr.Logger.Warn().Err(err).Msgf("protocol job failed: %s", key)
	}
	return err
}

// TriggerProtocolJob runs one protocol job immediately.
func (d *Downloader) TriggerProtocolJob(ctx context.Context, protocol, name string) error {
	s := d.protocolJobs
	if s == nil {
		return ErrProtocolJobNotFound
	}
	s.mu.Lock()
	_, ok := s.jobs[protocol+"/"+name]
	s.mu.Unlock()
	if !ok {
		return ErrProtocolJobNotFound
	}
	err := s.trigger(protocol+"/"+name, fetcher.TriggerManual)
	if errors.Is(err, fetcher.ErrJobSkipped) {
		return nil
	}
	return err
}

// ProtocolJobs describes every registered protocol job for the panel.
type ProtocolJobInfo struct {
	Protocol    string    `json:"protocol"`
	Name        string    `json:"name"`
	Every       int64     `json:"every"`
	Timeout     int64     `json:"timeout"`
	LastSuccess time.Time `json:"lastSuccess"`
	Failures    int       `json:"failures"`
}

func (d *Downloader) GetProtocolJobs() []ProtocolJobInfo {
	s := d.protocolJobs
	if s == nil {
		return []ProtocolJobInfo{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]ProtocolJobInfo, 0, len(s.jobs))
	keys := make([]string, 0, len(s.jobs))
	for key := range s.jobs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		entry := s.jobs[key]
		result = append(result, ProtocolJobInfo{
			Protocol:    entry.protocol,
			Name:        entry.job.Name,
			Every:       int64(entry.job.Every / time.Second),
			Timeout:     int64(entry.job.Timeout / time.Second),
			LastSuccess: entry.state.LastSuccess,
			Failures:    entry.state.Failures,
		})
	}
	return result
}

func (d *Downloader) closeProtocolJobs() {
	s := d.protocolJobs
	if s == nil || s.stop == nil {
		return
	}
	s.stop()
}

// readProtocolConfig decodes the stored protocol config into dst.
func (d *Downloader) readProtocolConfig(protocol string, dst any) bool {
	return d.getProtocolConfig(protocol, dst)
}

// updateProtocolState applies a change to the protocol config/state pair and
// persists only the state section, so a job can never overwrite user config.
func (d *Downloader) updateProtocolState(protocol string, change func(config, state json.RawMessage) (any, error)) error {
	d.lock.Lock()
	defer d.lock.Unlock()

	cfg := d.cfg.DownloaderStoreConfig
	if cfg == nil || cfg.ProtocolConfig == nil {
		return ErrUnSupportedProtocol
	}
	rawConfig, ok := cfg.ProtocolConfig[protocol]
	if !ok || rawConfig == nil {
		return ErrUnSupportedProtocol
	}

	configJSON, err := json.Marshal(rawConfig)
	if err != nil {
		return err
	}
	var envelope struct {
		State json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(configJSON, &envelope); err != nil {
		return err
	}
	if len(envelope.State) == 0 {
		envelope.State = json.RawMessage("{}")
	}

	newState, err := change(configJSON, envelope.State)
	if err != nil {
		return err
	}
	if newState == nil {
		return nil
	}
	stateJSON, err := json.Marshal(newState)
	if err != nil {
		return err
	}

	var target map[string]any
	if err := json.Unmarshal(configJSON, &target); err != nil {
		return err
	}
	target["state"] = json.RawMessage(stateJSON)
	cfg.ProtocolConfig[protocol] = target
	return d.storage.Put(bucketConfig, "config", cfg)
}
