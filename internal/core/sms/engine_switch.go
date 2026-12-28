package sms

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// StopEngine closes the active runtime and waits for its ports to be released.
// For an externally managed engine it only detaches Owl; the external service stays running.
type StopEngine func(context.Context) error

// EngineOperations supplies the runtime and the existing Owl config store.
// Start returns only after its API/hook setup is ready. A failed Start must clean up
// any resources it acquired; the previous engine may need the same ports.
type EngineOperations struct {
	Check func(EngineMode) error
	Probe func(context.Context, EngineMode) error
	Start func(context.Context, EngineMode) (StopEngine, error)
	Save  func(EngineMode) error
}

// EngineSwitch serializes the effective engine and config changes.
type EngineSwitch struct {
	mu     sync.Mutex
	check  func(EngineMode) error
	probe  func(context.Context, EngineMode) error
	start  func(context.Context, EngineMode) (StopEngine, error)
	save   func(EngineMode) error
	active EngineMode
	stop   StopEngine
}

func NewEngineSwitch(ops EngineOperations) *EngineSwitch {
	return &EngineSwitch{check: ops.Check, probe: ops.Probe, start: ops.Start, save: ops.Save}
}

// Active is the selected runtime, not proof that a remote service is reachable.
func (s *EngineSwitch) Active() EngineMode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// Start attaches the selected engine without changing persistent configuration.
func (s *EngineSwitch) Start(ctx context.Context, mode EngineMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != "" {
		return fmt.Errorf("已有流媒体引擎: %s", s.active)
	}
	return s.activate(ctx, mode)
}

// Switch 先验证再停旧启新，同一引擎也要把自动选择转为明确偏好。
func (s *EngineSwitch) Switch(ctx context.Context, target EngineMode) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.check(target); err != nil {
		return err
	}
	if s.active == target {
		return s.save(target)
	}
	// Only an explicit switch probes the remote target. Startup and recovery
	// keep their existing reconnect behavior.
	if s.probe != nil {
		if err := s.probe(ctx, target); err != nil {
			return fmt.Errorf("%w: %w", ErrEngineProbeFailed, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	previous := s.active
	if err := s.deactivate(ctx); err != nil {
		return fmt.Errorf("停止当前流媒体引擎失败: %w", err)
	}
	if err := s.activate(ctx, target); err != nil {
		return s.restore(previous, fmt.Errorf("启动目标流媒体引擎失败: %w", err))
	}
	if err := s.save(target); err != nil {
		updateErr := fmt.Errorf("保存流媒体引擎失败: %w", err)
		cleanup, cancel := context.WithTimeout(context.Background(), engineRecoveryTimeout)
		defer cancel()
		if stopErr := s.deactivate(cleanup); stopErr != nil {
			return errors.Join(updateErr, fmt.Errorf("停止目标引擎失败，未重启旧引擎: %w", stopErr))
		}
		return s.restore(previous, updateErr)
	}
	return nil
}

var ErrEngineProbeFailed = errors.New("目标媒体引擎预检失败")

const engineRecoveryTimeout = 15 * time.Second

// restore uses a separate timeout so disconnecting the settings page doesn't prevent recovery.
func (s *EngineSwitch) restore(previous EngineMode, cause error) error {
	if previous == "" {
		return cause
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineRecoveryTimeout)
	defer cancel()
	if err := s.activate(ctx, previous); err != nil {
		return errors.Join(cause, fmt.Errorf("恢复 %s 失败: %w", previous, err))
	}
	return fmt.Errorf("切换失败，已恢复 %s: %w", previous, cause)
}

// Close stops the active engine without changing the preference.
func (s *EngineSwitch) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deactivate(ctx)
}

func (s *EngineSwitch) activate(ctx context.Context, mode EngineMode) error {
	stop, err := s.start(ctx, mode)
	if err != nil {
		return err
	}
	if stop == nil {
		return errors.New("流媒体运行器没有返回停止方法")
	}
	s.active, s.stop = mode, stop
	return nil
}

func (s *EngineSwitch) deactivate(ctx context.Context) error {
	if s.stop == nil {
		return nil
	}
	if err := s.stop(ctx); err != nil {
		return err
	}
	s.active, s.stop = "", nil
	return nil
}
