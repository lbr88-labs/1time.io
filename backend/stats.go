package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	pageHitTotalKey        = "stats:page:hits:total"
	pageHitDayKeyPrefix    = "stats:page:hits:day:"
	storedTextTotalKey     = "stats:stored:text:total"
	storedTextDayKeyPrefix = "stats:stored:text:day:"
	storedFileTotalKey     = "stats:stored:file:total"
	storedFileDayKeyPrefix = "stats:stored:file:day:"
	statsHistoryTTL        = time.Hour * 24 * 60
	statsFlushInterval     = time.Second * 10
	statPageCount          = 3
)

type statPageIndex int
type storedCounterKind int

const (
	statPageHome statPageIndex = iota
	statPageBlog
	statPagePassword
)

const (
	storedCounterText storedCounterKind = iota
	storedCounterFile
)

var statPageNames = [statPageCount]string{
	"home",
	"blog",
	"password",
}

type pageHitSnapshot [statPageCount]int64

type StatsSnapshot struct {
	OverallStoredSecrets int64            `json:"overallStoredSecrets"`
	OverallStoredFiles   int64            `json:"overallStoredFiles"`
	PendingPageHits      map[string]int64 `json:"pendingPageHits"`
	PendingPageHitsTotal int64            `json:"pendingPageHitsTotal"`
	FlushIntervalSeconds int64            `json:"flushIntervalSeconds"`
}

type StatsManager struct {
	mu                   sync.Mutex
	pendingPageHits      pageHitSnapshot
	overallStoredSecrets atomic.Int64
	overallStoredFiles   atomic.Int64
}

var appStats = NewStatsManager()

func NewStatsManager() *StatsManager {
	return &StatsManager{}
}

func (s *StatsManager) Start(ctx context.Context) {
	if err := s.loadOverallStoredCounters(ctx); err != nil {
		log.Print("Loading overall stats failed")
	}

	go s.flushLoop(ctx)
}

func (s *StatsManager) RecordPageHit(page statPageIndex) {
	s.mu.Lock()
	s.pendingPageHits[page]++
	s.mu.Unlock()
}

func (s *StatsManager) AddStoredSecrets(delta int64) {
	s.overallStoredSecrets.Add(delta)
}

func (s *StatsManager) AddStoredFiles(delta int64) {
	s.overallStoredFiles.Add(delta)
}

func (s *StatsManager) GetOverallStoredSecrets() int64 {
	return s.overallStoredSecrets.Load()
}

func (s *StatsManager) GetOverallStoredFiles() int64 {
	return s.overallStoredFiles.Load()
}

func (s *StatsManager) GetSnapshot() StatsSnapshot {
	s.mu.Lock()
	pendingPageHits := s.pendingPageHits
	s.mu.Unlock()

	snapshot := StatsSnapshot{
		OverallStoredSecrets: s.GetOverallStoredSecrets(),
		OverallStoredFiles:   s.GetOverallStoredFiles(),
		PendingPageHits:      make(map[string]int64, statPageCount),
		FlushIntervalSeconds: int64(statsFlushInterval / time.Second),
	}

	for page, delta := range pendingPageHits {
		pageName := statPageNames[page]
		snapshot.PendingPageHits[pageName] = delta
		snapshot.PendingPageHitsTotal += delta
	}

	return snapshot
}

func (s *StatsManager) loadOverallStoredCounters(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	textTotal, err := getOverallStoredCounterFromRedis(ctx, storedCounterText)
	if err != nil {
		return err
	}

	fileTotal, err := getOverallStoredCounterFromRedis(ctx, storedCounterFile)
	if err != nil {
		return err
	}

	s.overallStoredSecrets.Store(textTotal)
	s.overallStoredFiles.Store(fileTotal)

	return nil
}

func (s *StatsManager) flushLoop(ctx context.Context) {
	ticker := time.NewTicker(statsFlushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.flushPageHits(ctx); err != nil {
				log.Print("Flushing page-hit stats failed")
			}
		}
	}
}

func (s *StatsManager) flushPageHits(ctx context.Context) error {
	pageHits, hasPageHits := s.snapshotPageHits()
	if !hasPageHits {
		return nil
	}

	if err := flushPageHitCounters(ctx, pageHits, time.Now().UTC()); err != nil {
		s.mergePageHits(pageHits)
		return err
	}

	return nil
}

func (s *StatsManager) snapshotPageHits() (pageHitSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pendingPageHits.isEmpty() {
		return pageHitSnapshot{}, false
	}

	pageHits := s.pendingPageHits
	s.pendingPageHits = pageHitSnapshot{}
	return pageHits, true
}

func (s *StatsManager) mergePageHits(pageHits pageHitSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for page, delta := range pageHits {
		s.pendingPageHits[page] += delta
	}
}

func (p pageHitSnapshot) isEmpty() bool {
	for _, delta := range p {
		if delta != 0 {
			return false
		}
	}

	return true
}

func getStatPageIndex(page string) (statPageIndex, bool) {
	switch page {
	case "home":
		return statPageHome, true
	case "blog":
		return statPageBlog, true
	case "password":
		return statPagePassword, true
	default:
		return 0, false
	}
}

func getStatsDay(now time.Time) string {
	return now.UTC().Format("20060102")
}

func getStoredCounterDayKey(kind storedCounterKind, now time.Time) string {
	switch kind {
	case storedCounterText:
		return storedTextDayKeyPrefix + getStatsDay(now)
	case storedCounterFile:
		return storedFileDayKeyPrefix + getStatsDay(now)
	default:
		return storedTextDayKeyPrefix + getStatsDay(now)
	}
}

func getStoredCounterTotalKey(kind storedCounterKind) string {
	switch kind {
	case storedCounterText:
		return storedTextTotalKey
	case storedCounterFile:
		return storedFileTotalKey
	default:
		return storedTextTotalKey
	}
}

func getPageHitDayKey(now time.Time) string {
	return pageHitDayKeyPrefix + getStatsDay(now)
}

func incrementStoredCounter(ctx context.Context, kind storedCounterKind, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	totalKey := getStoredCounterTotalKey(kind)
	dayKey := getStoredCounterDayKey(kind, now)

	_, err := redisClient.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Incr(ctx, totalKey)
		pipe.Incr(ctx, dayKey)
		pipe.Expire(ctx, dayKey, statsHistoryTTL)
		return nil
	})
	if err != nil {
		return err
	}

	switch kind {
	case storedCounterFile:
		appStats.AddStoredFiles(1)
	default:
		appStats.AddStoredSecrets(1)
	}
	return nil
}

func flushPageHitCounters(ctx context.Context, pageHits pageHitSnapshot, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, redisTimeout)
	defer cancel()
	dayKey := getPageHitDayKey(now)

	_, err := redisClient.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		for page, delta := range pageHits {
			if delta == 0 {
				continue
			}

			pageName := statPageNames[page]
			pipe.HIncrBy(ctx, pageHitTotalKey, pageName, delta)
			pipe.HIncrBy(ctx, dayKey, pageName, delta)
		}
		pipe.Expire(ctx, dayKey, statsHistoryTTL)
		return nil
	})

	return err
}

func getOverallStoredCounterFromRedis(ctx context.Context, kind storedCounterKind) (int64, error) {
	total, err := redisClient.Get(ctx, getStoredCounterTotalKey(kind)).Int64()
	if err == redis.Nil {
		return 0, nil
	}

	return total, err
}

func apiStat(r *http.Request) (responseCode int, response []byte) {
	responseCode = http.StatusNoContent

	var payload struct {
		Page string `json:"page"`
	}

	if err := decodeJSON(r, &payload); err != nil && err != io.EOF {
		return bodyError(err)
	}

	if page, ok := getStatPageIndex(payload.Page); ok {
		appStats.RecordPageHit(page)
	}

	return
}

func apiStatSnapshot() (responseCode int, response []byte) {
	responseCode = http.StatusOK
	response, _ = json.Marshal(appStats.GetSnapshot())
	return
}
