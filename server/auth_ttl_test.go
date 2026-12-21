package server

import (
	"testing"
	"time"
)

func TestSessionTTLDefaultsAndEnvOverride(t *testing.T) {
	t.Setenv("ARTEX_JWT_TTL", "")
	if got := sessionTTL(); got != jwtTTL {
		t.Fatalf("default sessionTTL = %v, want %v", got, jwtTTL)
	}
	t.Setenv("ARTEX_JWT_TTL", "2160h")
	if got := sessionTTL(); got != 90*24*time.Hour {
		t.Fatalf("90d sessionTTL = %v, want 2160h", got)
	}
	t.Setenv("ARTEX_JWT_TTL", "not-a-duration")
	if got := sessionTTL(); got != jwtTTL {
		t.Fatalf("invalid sessionTTL = %v, want default %v", got, jwtTTL)
	}
}
