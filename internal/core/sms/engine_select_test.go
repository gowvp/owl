package sms

import (
	"errors"
	"testing"

	"github.com/gowvp/owl/internal/conf"
)

func TestResolveMediaEngine(t *testing.T) {
	all := EngineAvailability{GoZLM: true, NativeZLM: true, Lal: true}
	for _, tc := range []struct {
		name      string
		mode      EngineMode
		legacy    conf.Media
		available EngineAvailability
		want      EngineMode
		err       error
	}{
		{"new install", "", conf.Media{}, all, EngineGoZLM, nil},
		{"old defaults", "", conf.DefaultConfig().Media, all, EngineGoZLM, nil},
		{"docker DNS is remote", "", conf.Media{IP: "zlmediakit", HTTPPort: 80, Type: "zlm"}, all, EngineRemoteZLM, nil},
		{"same host external port", "", conf.Media{IP: "127.0.0.1", HTTPPort: 8080, Type: "zlm"}, all, EngineGoZLM, nil},
		{"legacy lal", "", conf.Media{IP: "lalmax", HTTPPort: 8080, Type: "lalmax"}, all, EngineLal, nil},
		{"manual native stays selected", EngineNativeZLM, conf.Media{IP: "zlmediakit", HTTPPort: 80}, all, EngineNativeZLM, nil},
		{"no Go build", "", conf.Media{}, EngineAvailability{NativeZLM: true, Lal: true}, EngineNativeZLM, nil},
		{"lal last", "", conf.Media{}, EngineAvailability{Lal: true}, EngineLal, nil},
		{"manual native missing", EngineNativeZLM, conf.Media{}, EngineAvailability{GoZLM: true}, "", ErrEngineUnavailable},
		{"manual remote must be configured", EngineRemoteZLM, conf.Media{}, all, "", ErrEngineUnavailable},
		{"unknown", "bad-mode", conf.Media{}, all, "", ErrEngineUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveMediaEngine(tc.mode, tc.legacy, tc.available)
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("got %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
}
