package proc

import (
	"testing"
	"time"
)

func TestEffectiveTimeoutUsesDefaultWhenUnset(t *testing.T) {
	prev := SetDefaultTimeout(0)
	t.Cleanup(func() { SetDefaultTimeout(prev) })
	SetDefaultTimeout(0)
	if got := EffectiveTimeout(0); got != DefaultTimeout {
		t.Fatalf("EffectiveTimeout(0) = %v, want %v", got, DefaultTimeout)
	}
	if got := EffectiveTimeout(3 * time.Second); got != 3*time.Second {
		t.Fatalf("explicit = %v", got)
	}
}

func TestSetDefaultTimeoutRejectsNonPositive(t *testing.T) {
	prev := SetDefaultTimeout(5 * time.Second)
	t.Cleanup(func() { SetDefaultTimeout(prev) })
	SetDefaultTimeout(-1)
	if got := CurrentDefaultTimeout(); got != DefaultTimeout {
		t.Fatalf("after invalid set: %v", got)
	}
	SetDefaultTimeout(1500 * time.Millisecond)
	if got := CurrentDefaultTimeout(); got != 1500*time.Millisecond {
		t.Fatalf("got %v", got)
	}
}
