package sip

import (
	"log/slog"
	"slices"
	"time"
)

// Collector accumulates one full directory snapshot per device. Start and
// entries share a FIFO so even an immediate reply follows its registration.
type Collector[T any] struct {
	data map[string]*Content[T]
	msg  chan *CollectorMsg[T]

	noRepeatFn NoRepeatFn[T]
}

func (c *Collector[T]) Run(key string) <-chan struct{} {
	done := make(chan struct{})
	c.msg <- &CollectorMsg[T]{Key: key, done: done}
	return done
}

func (c *Collector[T]) Write(info *CollectorMsg[T]) {
	c.msg <- info
}

type CollectorMsg[T any] struct {
	Key   string
	Data  *T
	Total int
	done  chan struct{}
}

type NoRepeatFn[T any] func(*T, *T) bool

// newCollector 创建一个新的收集器
// noRepeatFn 用于提前去重，避免重复数据存储
func NewCollector[T any](noRepeatFn NoRepeatFn[T]) *Collector[T] {
	return &Collector[T]{
		data: make(map[string]*Content[T]),
		msg:  make(chan *CollectorMsg[T], 512),

		noRepeatFn: noRepeatFn,
	}
}

type Content[T any] struct {
	deadline time.Time
	data     []*T
	done     chan struct{}
}

func (c *Collector[T]) Start(save func(string, []*T)) {
	check := time.NewTicker(time.Second)
	defer check.Stop()
	for {
		select {
		case now := <-check.C:
			for key, v := range c.data {
				if now.After(v.deadline) {
					// Never apply a partial snapshot after incremental notifications have
					// begun. SaveChannels marks all channels absent from a snapshot offline.
					slog.Debug("目录查询超时，跳过不完整目录", "device", key, "received", len(v.data))
					close(v.done)
					delete(c.data, key)
				}
			}
		case m := <-c.msg:
			v := c.data[m.Key]
			if m.done != nil {
				if v != nil {
					close(v.done)
				}
				c.data[m.Key] = &Content[T]{done: m.done, deadline: time.Now().Add(7 * time.Second)}
				continue
			}
			if v == nil {
				continue
			}
			if m.Data != nil && !slices.ContainsFunc(v.data, func(item *T) bool { return c.noRepeatFn(item, m.Data) }) {
				v.data = append(v.data, m.Data)
				v.deadline = time.Now().Add(7 * time.Second)
			}
			if len(v.data) >= m.Total {
				if len(v.data) > 0 {
					save(m.Key, v.data)
				}
				close(v.done)
				delete(c.data, m.Key)
			}
		}
	}
}
