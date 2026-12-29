package gbsim

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	errPlaybackSeek = errors.New("playback seek")
	errPlaybackEnd  = errors.New("playback completed")
)

type playbackControl struct {
	mu         sync.Mutex
	changed    chan struct{}
	generation uint64
	position   int64 // 90kHz ticks relative to requested recording start
	duration   int64
	paused     bool
	scale      float64
}

func newPlaybackControl(seconds int64, scale float64) *playbackControl {
	return &playbackControl{duration: seconds * 90000, scale: scale, changed: make(chan struct{})}
}

type playbackCommand struct {
	pause    bool
	scale    *float64
	position *int64
}

// The body is MANSRTSP transported inside SIP INFO. A range is relative to
// the requested historical interval; on stream-copy sources the nearest
// preceding keyframe is used by the underlying MP4 demuxer.
func parsePlaybackCommand(body string) (playbackCommand, error) {
	var c playbackCommand
	lines := strings.Split(strings.TrimSpace(body), "\n")
	first := strings.Fields(lines[0])
	if len(first) < 2 || !strings.EqualFold(first[1], "RTSP/1.0") {
		return c, errors.New("invalid MANSRTSP request")
	}
	switch strings.ToUpper(first[0]) {
	case "PAUSE":
		c.pause = true
	case "PLAY":
	default:
		return c, errors.New("unsupported MANSRTSP command")
	}
	for _, raw := range lines[1:] {
		key, v, _ := strings.Cut(strings.TrimSpace(raw), ":")
		switch strings.ToLower(key) {
		case "scale":
			f, e := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if e != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0.25 || f > 8 {
				return c, errors.New("invalid playback scale")
			}
			c.scale = &f
		case "range":
			v = strings.TrimSpace(v)
			if !strings.HasPrefix(strings.ToLower(v), "npt=") {
				return c, errors.New("unsupported playback range")
			}
			span := v[4:]
			if strings.HasPrefix(span, "-") {
				return c, errors.New("invalid playback range")
			}
			value, _, _ := strings.Cut(span, "-")
			if value == "" || strings.EqualFold(value, "now") {
				continue
			}
			f, e := strconv.ParseFloat(value, 64)
			if e != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > float64(maxRecordRange/time.Second) {
				return c, errors.New("invalid playback range")
			}
			c.position = new(int64(f * 90000))
		}
	}
	return c, nil
}

func (c *playbackControl) apply(cmd playbackCommand) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cmd.position != nil {
		if *cmd.position >= c.duration {
			return errors.New("seek outside recording interval")
		}
		c.position = *cmd.position
		c.generation++
	}
	if cmd.scale != nil {
		c.scale = *cmd.scale
	}
	c.paused = cmd.pause
	close(c.changed)
	c.changed = make(chan struct{})
	return nil
}

func (c *playbackControl) snapshot() (uint64, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation, c.position
}

// Pace each access unit in media time. Pause and speed changes interrupt the
// timer; a seek restarts the demuxer and advances the monotonically stamped
// output on a fresh keyframe, without replacing the RTP connection.
func (c *playbackControl) wait(ctx context.Context, generation uint64, position, delta int64) error {
	remaining := float64(max(delta, 0))
	for {
		c.mu.Lock()
		if generation != c.generation {
			c.mu.Unlock()
			return errPlaybackSeek
		}
		if position >= c.duration {
			c.mu.Unlock()
			return errPlaybackEnd
		}
		paused, scale, changed := c.paused, c.scale, c.changed
		if !paused && remaining <= 0 {
			c.position = position
			c.mu.Unlock()
			return nil
		}
		c.mu.Unlock()
		if paused {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-changed:
			}
			continue
		}
		start := time.Now()
		timer := time.NewTimer(time.Duration(remaining / scale * float64(time.Second) / 90000))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-changed:
			timer.Stop()
			remaining -= time.Since(start).Seconds() * scale * 90000
		case <-timer.C:
			remaining = 0
		}
	}
}

func (m *MP4) playHistorical(ctx context.Context, start int64, c *playbackControl, send func([]byte, uint64) error) error {
	var nextBase int64
	for {
		generation, position := c.snapshot()
		offset := time.Duration(0)
		if m.duration > 0 {
			// Every five-minute synthetic segment uses the same source.
			offset = (time.Duration(start%int64(recordSegment/time.Second))*time.Second + time.Duration(position/90000)*time.Second + time.Duration(position%90000)*time.Second/90000) % m.duration
		}
		var first, last int64
		var haveFirst bool
		base := nextBase
		mux := psMux{audio: m.audio}
		// Historical input is read ahead without -re. Keep at most the
		// current video timestamp interval, so the next video DTS supplies
		// the actual duration rather than assuming a fixed frame rate. Audio
		// duration is known exactly from PCMA sample count. Only emitted units
		// advance the common seek base; discarded lookahead never does.
		var pending []accessUnit
		pendingBytes := 0
		emit := func(a accessUnit, videoDuration int64) error {
			elapsed := max(a.dts-first, 0)
			delta := max(a.dts-last, 0)
			if e := c.wait(ctx, generation, position+elapsed, delta); e != nil {
				return e
			}
			last = a.dts
			a.pts = base + (a.pts - first)
			a.dts = base + elapsed
			if err := send(mux.pack(a), uint64(a.dts)); err != nil {
				return err
			}
			if a.audio {
				// Mono 8kHz G711A is one encoded byte per sample; ceil to the
				// 90kHz clock so a partial final sample cannot overlap a seek.
				nextBase = max(nextBase, a.dts+(int64(len(a.data))*90000+7999)/8000)
			} else {
				nextBase = max(nextBase, max(a.dts, a.pts)+videoDuration)
			}
			return nil
		}
		err := m.playUnits(ctx, false, offset, func(p tsProgram) error { mux.codec = p.video; return nil }, func(a accessUnit) error {
			if !haveFirst {
				if a.audio || !a.key {
					return nil
				}
				first, last, haveFirst = a.dts, a.dts, true
			}
			if !a.audio && len(pending) > 0 && a.dts > pending[0].dts {
				duration := a.dts - pending[0].dts
				for _, u := range pending {
					if e := emit(u, duration); e != nil {
						return e
					}
				}
				clear(pending)
				pending = pending[:0]
				pendingBytes = 0
			}
			pendingBytes += len(a.data)
			if pendingBytes > maxMuxQueue {
				return errors.New("video interval exceeds historical timing buffer")
			}
			pending = append(pending, a)
			return nil
		})
		if errors.Is(err, errPlaybackSeek) {
			continue
		}
		return err
	}
}
