package sms

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestSwitchEngineRestoresPreviousOnFailure(t *testing.T) {
	ctx := context.Background()
	failure := errors.New("remote connection failed")
	for _, tc := range []struct {
		name              string
		startErr, saveErr error
		want              []string
	}{
		{"remote startup failure", failure, nil, []string{"check:remote-zlm", "stop:go-zlm", "start:remote-zlm", "start:go-zlm"}},
		{"config write failure", nil, failure, []string{"check:remote-zlm", "stop:go-zlm", "start:remote-zlm", "save:remote-zlm", "stop:remote-zlm", "start:go-zlm"}},
		{"success", nil, nil, []string{"check:remote-zlm", "stop:go-zlm", "start:remote-zlm", "save:remote-zlm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			state := newTestEngineSwitch(&calls, tc.startErr, tc.saveErr)
			if err := state.Start(ctx, EngineGoZLM); err != nil {
				t.Fatal(err)
			}
			calls = nil
			err := state.Switch(ctx, EngineRemoteZLM)
			if tc.startErr != nil || tc.saveErr != nil {
				if !errors.Is(err, failure) || state.Active() != EngineGoZLM {
					t.Fatalf("failed switch did not restore: %v active=%s", err, state.Active())
				}
			} else if err != nil || state.Active() != EngineRemoteZLM {
				t.Fatalf("switch failed: %v active=%s", err, state.Active())
			}
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("calls=%v want %v", calls, tc.want)
			}
		})
	}
}

func TestSwitchEngineRejectedTargetDoesNotStopCurrent(t *testing.T) {
	ctx := context.Background()
	var calls []string
	state := newTestEngineSwitch(&calls, nil, nil)
	if err := state.Start(ctx, EngineGoZLM); err != nil {
		t.Fatal(err)
	}
	state.check = func(EngineMode) error { return ErrEngineUnavailable }
	calls = nil
	if err := state.Switch(ctx, EngineRemoteZLM); !errors.Is(err, ErrEngineUnavailable) {
		t.Fatal(err)
	}
	if len(calls) != 0 || state.Active() != EngineGoZLM {
		t.Fatalf("unexpected side effects: %v", calls)
	}
}

func newTestEngineSwitch(calls *[]string, startErr, saveErr error) *EngineSwitch {
	return NewEngineSwitch(EngineOperations{
		Check: func(m EngineMode) error { *calls = append(*calls, "check:"+string(m)); return nil },
		Start: func(_ context.Context, m EngineMode) (StopEngine, error) {
			*calls = append(*calls, "start:"+string(m))
			if m == EngineRemoteZLM && startErr != nil {
				return nil, startErr
			}
			return func(context.Context) error { *calls = append(*calls, "stop:"+string(m)); return nil }, nil
		},
		Save: func(m EngineMode) error { *calls = append(*calls, "save:"+string(m)); return saveErr },
	})
}
