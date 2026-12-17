package sip

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const txIdleTimeout = 20 * time.Second

// ErrResponseTimeout 等待 SIP 响应超时（事务被关闭或上下文截止）。
var ErrResponseTimeout = errors.New("sip response timeout")

var activeTX *transacionts

type transacionts struct {
	txs map[string]*Transaction
	rwm *sync.RWMutex
}

func (txs *transacionts) newTX(key string, conn Connection) *Transaction {
	tx := NewTransaction(key, conn)
	txs.rwm.Lock()
	txs.txs[key] = tx
	txs.rwm.Unlock()
	return tx
}

func (txs *transacionts) getTX(key string) *Transaction {
	txs.rwm.RLock()
	tx, ok := txs.txs[key]
	if !ok {
		tx = nil
	}
	txs.rwm.RUnlock()
	return tx
}

func (txs *transacionts) rmTX(tx *Transaction) {
	txs.rwm.Lock()
	delete(txs.txs, tx.key)
	txs.rwm.Unlock()
}

// Transaction Transaction
type Transaction struct {
	conn   Connection
	key    string
	resp   chan *Response
	active chan int
	once   sync.Once
	// gotResp 标记是否已收到过任意响应（含 100 Trying）。
	// 用于 UDP 重传判定：已收到响应则不再重传请求。
	gotResp atomic.Bool
	// customIdle 覆盖本事务的空闲超时（纳秒；0=用默认 txIdleTimeout）。
	// 慢设备（如 NVR 被目录查询占住时 200 OK 要 40s+）可在发送后调用 SetIdleTimeout 放宽。
	customIdle atomic.Int64
}

// NewTransaction NewTransaction
func NewTransaction(key string, conn Connection) *Transaction {
	// logrus.Traceln("new tx", key, time.Now().Format("2006-01-02 15:04:05"))
	tx := &Transaction{conn: conn, key: key, resp: make(chan *Response, 10), active: make(chan int, 1)}
	go tx.watch()
	return tx
}

// Key Key
func (tx *Transaction) Key() string {
	return tx.key
}

// idleTimeout 当前事务的空闲超时（自定义优先）
func (tx *Transaction) idleTimeout() time.Duration {
	if d := tx.customIdle.Load(); d > 0 {
		return time.Duration(d)
	}
	return txIdleTimeout
}

// SetIdleTimeout 放宽/缩短本事务的空闲超时（对已运行 watch 立即生效）。
// 供慢设备回放/下载 INVITE 使用：收到 100 Trying 后放宽到 60s 以接住设备忙碌时的迟到 200 OK。
func (tx *Transaction) SetIdleTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	tx.customIdle.Store(int64(d))
	tx.sendActive(1) // 重置 watch 计时器，使其按新超时重新计时
}

func (tx *Transaction) watch() {
	timer := time.NewTimer(tx.idleTimeout())
	defer timer.Stop()
	for {
		select {
		case _, ok := <-tx.active:
			// Close() 关闭 active 后必须退出；否则已关闭 channel 会让 select
			// 立刻命中，并在循环里反复创建 time.After，把 CPU 打满。
			if !ok {
				return
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(tx.idleTimeout())
		case <-timer.C:
			tx.Close()
			return
		}
	}
}

// Responses lets a caller wait for SIP errors alongside an asynchronous MESSAGE.
// Use it instead of GetResponse, never concurrently with it.
func (tx *Transaction) Responses() <-chan *Response { return tx.resp }

// GetResponse GetResponse
func (tx *Transaction) GetResponse() *Response {
	for {
		res := <-tx.resp
		if res == nil {
			return res
		}
		tx.sendActive(2)
		// logrus.Traceln("response tx", tx.key, time.Now().Format("2006-01-02 15:04:05"))
		if res.StatusCode() == http.StatusContinue || res.statusCode == http.StatusSwitchingProtocols {
			// Trying and Dialog Establishement 等待下一个返回
			continue
		}
		return res
	}
}

// GotResponse 是否已收到过任意响应（含临时响应）。供重传判定使用。
func (tx *Transaction) GotResponse() bool {
	return tx.gotResp.Load()
}

// WaitResponse 等待一个「已发送过首个副本」的请求的响应，支持 UDP 重传。
//
// 与 GetResponse 的区别：
//   - 受 ctx 约束，可在截止时主动返回，而不是死等 20s idle timeout；
//   - UDP 传输下，若 retransmitInterval 内仍未收到任何响应，按 RFC3261
//     以相同 branch/CallID 重传请求（丢包恢复），直到收到响应或 ctx 截止；
//   - TCP 传输可靠，不重传，仅等待。
//
// 收到 100/101 等临时响应时继续等待最终响应；收到 4xx/5xx 等最终响应立即返回
// （不重传错误响应）。调用方应已通过 tx.Request(req) 发送过首个请求副本。
func (tx *Transaction) WaitResponse(ctx context.Context, req *Request, retransmitInterval time.Duration) (*Response, error) {
	udp := tx.conn != nil && tx.conn.Network() == "udp" && retransmitInterval > 0
	var (
		timer *time.Timer
		tickC <-chan time.Time
	)
	if udp {
		timer = time.NewTimer(retransmitInterval)
		defer timer.Stop()
		tickC = timer.C
	}
	for {
		select {
		case res, ok := <-tx.resp:
			if !ok {
				// 事务已关闭（idle timeout 或显式 Close）
				return nil, ErrResponseTimeout
			}
			tx.sendActive(2)
			if res.StatusCode() == http.StatusContinue || res.StatusCode() == http.StatusSwitchingProtocols {
				// 临时响应，继续等待最终响应
				continue
			}
			return res, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tickC:
			// 尚未收到任何响应才重传，避免设备已确认后仍重复 INVITE
			if udp && !tx.gotResp.Load() {
				if err := tx.Request(req); err != nil {
					slog.Warn("SIP 请求重传失败", "txkey", tx.key, "err", err)
				}
			}
			timer.Reset(retransmitInterval)
		}
	}
}

// sendActive 通知 watch 重置空闲计时
// 为什么加 recover: watch 超时分支会并发 Close 关闭 active，
// 响应恰好在关闭后到达时，向已关闭 channel 发送会 panic，此处兜底
func (tx *Transaction) sendActive(v int) {
	defer func() {
		_ = recover()
	}()
	tx.active <- v
}

// Close Close
func (tx *Transaction) Close() {
	tx.once.Do(func() {
		if activeTX != nil {
			activeTX.rmTX(tx)
		}
		close(tx.resp)
		close(tx.active)
	})
}

// Response Response
func (tx *Transaction) receiveResponse(msg *Response) {
	defer func() {
		if r := recover(); r != nil {
			// logrus.Errorln("send to closed channel, txkey:", tx.key, "message: \n", msg.String())
		}
	}()
	// 无论缓冲是否已满，先标记已收到响应，避免 WaitResponse 误重传。
	tx.gotResp.Store(true)
	// logrus.Traceln("receiveResponse tx", tx.Key(), time.Now().Format("2006-01-02 15:04:05"))
	select {
	case tx.resp <- msg:
	default:
		slog.Warn("事务响应缓冲已满，丢弃响应", "txkey", tx.key)
		return
	}
	tx.active <- 1
}

// Respond Respond
func (tx *Transaction) Respond(res *Response) error {
	// logrus.Traceln("send response,to:", res.dest.String(), "txkey:", tx.key, "message: \n", res.String())
	_, err := tx.conn.WriteTo([]byte(res.String()), res.dest)
	return err
}

// Request Request
func (tx *Transaction) Request(req *Request) error {
	str := req.String()
	s := unsafe.Slice(unsafe.StringData(str), len(str))
	// logrus.Traceln("send request,to:", req.dest.String(), "txkey:", tx.key, "message: \n", req.String())
	_, err := tx.conn.WriteTo(s, req.dest)
	return err
}

func getTXKey(msg Message) (key string) {
	callid, ok := msg.CallID()
	if ok {
		key = callid.String()
		// NOTIFY can arrive before the SUBSCRIBE response. They share a dialog
		// but must not share a transaction or close each other's response queue.
		if seq, ok := msg.CSeq(); ok && (seq.MethodName == MethodSubscribe || seq.MethodName == MethodNotify) {
			key += "|" + seq.String()
		}
	} else {
		key = RandString(10)
	}
	return
}
