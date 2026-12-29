package gbs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
)

// PlaybackControlInput controls an existing dialog. Position is relative to
// the start of that dialog, never a new INVITE time range.
type PlaybackControlInput struct {
	Session  string   `json:"session" binding:"required"`
	Action   string   `json:"action" binding:"required"`
	Position *int64   `json:"position"`
	Speed    *float64 `json:"speed"`
}
type PlaybackControlState struct {
	Stream   string  `json:"stream"`
	Session  string  `json:"session"`
	Paused   bool    `json:"paused"`
	Speed    float64 `json:"speed"`
	Position *int64  `json:"position,omitempty"`
}

var ErrPlaybackSession = errors.New("回放会话不存在或已结束")

const playbackPauseSeconds = 86400

type PlaybackSIPError struct{ Status int }

func (e *PlaybackSIPError) Error() string {
	return fmt.Sprintf("设备拒绝回放控制: SIP %d", e.Status)
}

func (in PlaybackControlInput) header(duration int64) (string, error) {
	switch in.Action {
	case "pause", "resume":
		if in.Position != nil || in.Speed != nil {
			return "", errors.New("无效回放控制参数")
		}
		if in.Action == "pause" {
			return "PauseTime: now", nil
		}
		return "Range: npt=now-", nil
	case "seek":
		if in.Position == nil || in.Speed != nil || *in.Position < 0 || *in.Position >= duration {
			return "", errors.New("跳转位置超出录像区间")
		}
		return fmt.Sprintf("Range: npt=%d-", *in.Position), nil
	case "speed":
		if in.Speed == nil || in.Position != nil {
			return "", errors.New("无效倍速")
		}
		switch *in.Speed {
		case .25, .5, 1, 2, 4, 8:
			return fmt.Sprintf("Scale: %g", *in.Speed), nil
		}
		return "", errors.New("无效倍速")
	default:
		return "", errors.New("不支持的回放控制命令")
	}
}

func (s *Streams) dialogRequest(method string) *sip.Request {
	req := sip.NewRequestFromResponse(method, s.Resp)
	if c, ok := req.CSeq(); ok && method != sip.MethodACK && method != sip.MethodCancel {
		if s.CseqNo == 0 {
			s.CseqNo = c.SeqNo - 1
		}
		s.CseqNo++
		c.SeqNo = s.CseqNo
	}
	return req
}
func (s *Streams) controlRequest(in PlaybackControlInput, header string) *sip.Request {
	r := s.dialogRequest(sip.MethodInfo)
	s.rtspSeq++
	method := "PLAY"
	if in.Action == "pause" {
		method = "PAUSE"
	}
	r.SetBody([]byte(fmt.Sprintf("%s RTSP/1.0\r\nCSeq: %d\r\n%s\r\n\r\n", method, s.rtspSeq, header)), true)
	ct := sip.ContentType("Application/MANSRTSP")
	r.AppendHeader(&ct)
	r.AppendHeader(new(sip.MaxForwards(70)))
	return r
}
func (s *Server) PlaybackSession(channel *ipc.Channel) (PlaybackControlState, error) {
	ch, ok := s.memoryStorer.GetChannel(channel.DeviceID, channel.ChannelID)
	if !ok {
		return PlaybackControlState{}, ErrPlaybackSession
	}
	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()
	streamID := PlayStreamID(channel.ID, 1)
	p, ok := s.gb.streams.Load("play:" + channel.DeviceID + ":" + streamID)
	if !ok || p.Resp == nil || p.dialogID.Load() == nil || p.ended.Load() {
		return PlaybackControlState{}, ErrPlaybackSession
	}
	return p.playbackState(streamID, nil), nil
}
func (s *Streams) playbackState(streamID string, pos *int64) PlaybackControlState {
	call := s.dialogID.Load()
	if call == nil {
		return PlaybackControlState{}
	}
	return PlaybackControlState{Stream: streamID, Session: *call, Paused: s.paused, Speed: s.playbackSpeed, Position: pos}
}

func (s *Server) ControlPlayback(ctx context.Context, channel *ipc.Channel, in PlaybackControlInput) (PlaybackControlState, error) {
	ch, ok := s.memoryStorer.GetChannel(channel.DeviceID, channel.ChannelID)
	if !ok {
		return PlaybackControlState{}, ErrPlaybackSession
	}
	// The existing device mutex serializes INVITE, stop, and INFO. It also
	// prevents late controls of an old session from changing a replacement.
	ch.device.playMutex.Lock()
	defer ch.device.playMutex.Unlock()
	if err := ctx.Err(); err != nil {
		return PlaybackControlState{}, err
	}
	streamID := PlayStreamID(channel.ID, 1)
	key := "play:" + channel.DeviceID + ":" + streamID
	p, ok := s.gb.streams.Load(key)
	if !ok || p.Resp == nil || p.ended.Load() || p.dialogID.Load() == nil || p.T != 1 || p.playbackState(streamID, nil).Session != in.Session {
		return PlaybackControlState{}, ErrPlaybackSession
	}
	header, err := in.header(int64(p.E.Sub(p.S) / time.Second))
	if err != nil {
		return PlaybackControlState{}, err
	}
	if p.playbackMedia == nil {
		return PlaybackControlState{}, ErrPlaybackSession
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	targetPause := in.Action == "pause"
	// Change timeout protection before issuing INFO. If INFO fails, restore
	// the last confirmed state without relying on the canceled HTTP context.
	change := targetPause != p.paused
	if change {
		if err := s.gb.sms.SetRTPTimeoutPaused(ctx, p.playbackMedia, streamID, targetPause, playbackPauseSeconds); err != nil {
			return PlaybackControlState{}, fmt.Errorf("媒体超时保护设置失败: %w", err)
		}
	}
	rollback := func(err error) (PlaybackControlState, error) {
		if change {
			if current, ok := s.gb.streams.Load(key); ok && current == p && !p.ended.Load() {
				undoCtx, undoCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer undoCancel()
				if e := s.gb.sms.SetRTPTimeoutPaused(undoCtx, p.playbackMedia, streamID, p.paused, playbackPauseSeconds); e != nil {
					err = errors.Join(err, fmt.Errorf("媒体超时保护恢复失败: %w", e))
				}
			}
		}
		return PlaybackControlState{}, err
	}
	r := p.controlRequest(in, header)
	r.SetDestination(ch.Source())
	r.SetConnection(ch.Conn())
	tx, err := s.RequestContext(ctx, r)
	if err != nil {
		return rollback(err)
	}
	defer tx.Close()
	// No new INVITE/BYE and no fallback. INFO rejection is a real failure.
	resp, err := tx.WaitResponse(ctx, r, 0)
	if err != nil {
		return rollback(err)
	}
	if resp.StatusCode() != http.StatusOK {
		return rollback(&PlaybackSIPError{Status: resp.StatusCode()})
	}
	if current, ok := s.gb.streams.Load(key); !ok || current != p || p.ended.Load() {
		return PlaybackControlState{}, ErrPlaybackSession
	}
	p.paused = targetPause
	if in.Speed != nil {
		p.playbackSpeed = *in.Speed
	}
	return p.playbackState(streamID, in.Position), nil
}
