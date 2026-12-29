package sip

import (
	"context"
	"errors"
	"log/slog"
	"net"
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
	mu     sync.Mutex
	closed bool
	// gotResp 标记是否已收到过任意响应（含 100 Trying）。
	// 用于 UDP 重传判定：已收到响应则不再重传请求。
	gotResp atomic.Bool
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

func (tx *Transaction) watch() {
	timer := time.NewTimer(txIdleTimeout)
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
			timer.Reset(txIdleTimeout)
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

// 活跃通知只需一个待处理信号即可重置空闲计时。与 Close 共用锁，
// 不再依赖 recover 掩盖并发关闭 channel。
func (tx *Transaction) sendActive(v int) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if !tx.closed {
		tx.signalActive(v)
	}
}
func (tx *Transaction) signalActive(v int) {
	select {
	case tx.active <- v:
	default:
	}
}

// Close Close
func (tx *Transaction) Close() {
	tx.once.Do(func() {
		if activeTX != nil {
			activeTX.rmTX(tx)
		}
		tx.mu.Lock()
		defer tx.mu.Unlock()
		tx.closed = true
		close(tx.resp)
		close(tx.active)
	})
}
func (tx *Transaction) receiveResponse(msg *Response) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.closed {
		return
	}
	tx.gotResp.Store(true)
	select {
	case tx.resp <- msg:
		tx.signalActive(1)
	default:
		slog.Warn("事务响应缓冲已满，丢弃响应", "txkey", tx.key)
	}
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

// RequestContext sends through a context-aware owned connection, never spawning a detached write.
func (tx *Transaction) RequestContext(ctx context.Context, req *Request) error {
	c, ok := tx.conn.(interface {
		WriteToContext(context.Context, []byte, net.Addr) (int, error)
	})
	if !ok {
		return errors.New("SIP connection does not support context-aware writes")
	}
	str := req.String()
	_, err := c.WriteToContext(ctx, unsafe.Slice(unsafe.StringData(str), len(str)), req.dest)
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
