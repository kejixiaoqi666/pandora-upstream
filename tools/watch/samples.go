package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var sampleList = regexp.MustCompile(`^[a-f0-9]{16}:[0-9]{10}(,[a-f0-9]{16}:[0-9]{10})*$`)
var sampleWait = regexp.MustCompile(`^([a-f0-9]{16})\.([a-f0-9]{16})\.([0-9]{10})$`)

func (s *store) recordSamples(list string, now time.Time) {
	if s.Samples == nil {
		s.Samples = make(map[string]int64)
	}
	for item := range strings.SplitSeq(list, ",") {
		key, raw, ok := strings.Cut(item, ":")
		if !ok {
			continue
		}
		at, err := strconv.ParseInt(raw, 10, 64)
		if err == nil && at <= now.Unix() && at > s.Samples[key] {
			s.Samples[key] = at
		}
	}
	for key, at := range s.Samples {
		if at < now.Add(-7*24*time.Hour).Unix() {
			delete(s.Samples, key)
		}
	}
}

func (m *monitor) reportSamples(ctx context.Context, got map[string]string, at time.Time, watched ...string) {
	var hits []string
	for name, msg := range got {
		if msg == "" {
			digest := sha256.Sum256([]byte("node:" + probeName(name)))
			hits = append(hits, fmt.Sprintf("%x:%d", digest[:8], at.Unix()))
		}
	}
	m.mu.Lock()
	m.st.recordSamples(strings.Join(hits, ","), at)
	m.mu.Unlock()
	m.p.reportProbes(ctx, got, at, watched...)
}

// 只唤醒核验。下次 release-watch 仍列出同一等待项才重试，已登记新结论的等待编号随之失效。
func (s *store) sampleChanges(now time.Time, waits []string) []change {
	var out []change
	for _, wait := range waits {
		parts := sampleWait.FindStringSubmatch(wait)
		if parts == nil {
			continue
		}
		start, _ := strconv.ParseInt(parts[3], 10, 64)
		hit := s.Samples[parts[2]]
		key := "unverified:sample." + parts[1]
		if hit <= start || hit > now.Unix() || now.Sub(s.RelWoken[key]) < 2*time.Hour {
			continue
		}
		s.RelWoken[key] = now
		out = append(out, change{Check: "verify", Kind: "verify", Name: "待核验样本已出现", State: stateDown, Previous: stateOK, Since: now, Message: key})
	}
	return out
}
