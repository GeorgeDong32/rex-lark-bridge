package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

// The attachment inbox (`~/.config/rex-lark/inbox/`): how long files stay, and when that is looked at.
// Pure policy with injectable timers, so the budget and the schedule are tested directly instead of
// through a Feishu download.

const inboxRetentionMS = 7 * 24 * 3600 * 1000

// InboxSweepHour is the local hour at which the inbox is swept even when nothing new arrived.
const InboxSweepHour = 3

// MSUntilNextLocalHour: milliseconds until the next local HH:00 (tomorrow if today's has passed).
func MSUntilNextLocalHour(hour int, now time.Time) int64 {
	next := time.Date(now.Year(), now.Month(), now.Day(), hour, 0, 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	return next.Sub(now).Milliseconds()
}

// ScheduleDaily runs `task` every day at local HH:00. Returns a stop function.
func ScheduleDaily(hour int, task func(), timers Timers, now func() time.Time) (stop func()) {
	timers = timers.orBackground()
	if now == nil {
		now = time.Now
	}
	var handle any
	var run func()
	run = func() {
		defer func() { handle = timers.Set(run, time.Duration(MSUntilNextLocalHour(hour, now()))*time.Millisecond) }()
		task()
	}
	handle = timers.Set(run, time.Duration(MSUntilNextLocalHour(hour, now()))*time.Millisecond)
	stopped := false
	return func() {
		if !stopped {
			timers.Clear(handle)
			handle, stopped = nil, true
		}
	}
}

type PruneResult struct {
	Expired int64 `json:"expired"`
	Evicted int64 `json:"evicted"`
}

type keptFile struct {
	path    string
	mtimeMS int64
	size    int64
}

// PruneInbox enforces the inbox retention and, when `maxBytes` is not negative, the total size budget
// (oldest files first). Returns how many files each rule removed.
func PruneInbox(dir string, nowMS int64, maxBytes int64) PruneResult {
	var out PruneResult
	cutoff := nowMS - inboxRetentionMS
	var kept []keptFile
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out // no inbox yet
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		mtimeMS := info.ModTime().UnixMilli()
		if mtimeMS < cutoff {
			if os.Remove(p) == nil {
				out.Expired++
			}
			continue
		}
		kept = append(kept, keptFile{p, mtimeMS, info.Size()})
	}
	if maxBytes >= 0 {
		total := int64(0)
		for _, f := range kept {
			total += f.size
		}
		if total <= maxBytes {
			return out
		}
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].mtimeMS < kept[j].mtimeMS })
		for _, f := range kept {
			if total <= maxBytes {
				break
			}
			if os.Remove(f.path) == nil {
				total -= f.size
				out.Evicted++
			}
		}
	}
	return out
}

// InboxSweeper is the one sweeper of a bridge, whatever the number of profiles.
type InboxSweeper struct {
	dir        string
	maxBytes   int64
	debounceMS int64
	prune      func(dir string, nowMS int64, maxBytes int64) PruneResult
	timers     Timers
	now        func() time.Time
	onLog      func(message string)

	mu        sync.Mutex
	pending   any
	inFlight  chan struct{}
	result    PruneResult
	stopDaily func()
}

// InboxSweepDebounceMS: how long after a download the sweep waits for the others of the same burst.
const InboxSweepDebounceMS = 5_000

type SweeperOptions struct {
	Dir        string
	MaxBytes   int64 // negative: no budget
	DebounceMS int64
	Prune      func(dir string, nowMS int64, maxBytes int64) PruneResult
	Timers     Timers
	Now        func() time.Time
	OnLog      func(message string)
}

// NewInboxSweeper: after downloads (debounced) and once a night. The directory is only ever read between
// downloads, never on their path.
func NewInboxSweeper(o SweeperOptions) *InboxSweeper {
	s := &InboxSweeper{
		dir:        o.Dir,
		maxBytes:   o.MaxBytes,
		debounceMS: orValue(o.DebounceMS, InboxSweepDebounceMS),
		prune:      o.Prune,
		timers:     o.Timers.orBackground(),
		now:        time.Now,
		onLog:      o.OnLog,
	}
	if s.onLog == nil {
		s.onLog = func(string) {}
	}
	if s.prune == nil {
		s.prune = PruneInbox
	}
	if o.Now != nil {
		s.now = o.Now
	}
	s.stopDaily = ScheduleDaily(InboxSweepHour, func() { go s.Sweep(context.Background()) }, s.timers, s.now)
	return s
}

func orValue(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

// Sweep now; a sweep already running is joined, not duplicated.
func (s *InboxSweeper) Sweep(ctx context.Context) PruneResult {
	s.mu.Lock()
	if s.inFlight != nil {
		done := s.inFlight
		s.mu.Unlock()
		select {
		case <-done:
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.result
		case <-ctx.Done():
			return PruneResult{}
		}
	}
	s.inFlight = make(chan struct{})
	s.mu.Unlock()
	res := s.prune(s.dir, s.now().UnixMilli(), s.maxBytes)
	if res.Expired > 0 {
		s.onLog(fmt.Sprintf("inbox 清理：删除 %d 个超过 7 天的附件", res.Expired))
	}
	if res.Evicted > 0 {
		s.onLog(fmt.Sprintf("inbox 清理：超出 %s MiB 上限，从最旧的删了 %d 个", strconv.FormatInt(s.maxBytes/1048576, 10), res.Evicted))
	}
	s.mu.Lock()
	s.result = res
	close(s.inFlight)
	s.inFlight = nil
	s.mu.Unlock()
	return res
}

// Trigger: a download finished; sweep soon, once, however many downloads finish together.
func (s *InboxSweeper) Trigger() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil {
		return
	}
	s.pending = s.timers.Set(func() {
		s.mu.Lock()
		s.pending = nil
		s.mu.Unlock()
		go s.Sweep(context.Background())
	}, time.Duration(s.debounceMS)*time.Millisecond)
}

func (s *InboxSweeper) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopDaily()
	if s.pending != nil {
		s.timers.Clear(s.pending)
	}
	s.pending = nil
}
