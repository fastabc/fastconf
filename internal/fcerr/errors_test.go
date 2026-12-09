package fcerr

import (
	"errors"
	"fmt"
	"testing"
)

func TestSentinelHierarchy(t *testing.T) {
	sentinels := []error{
		ErrNoSources, ErrDecode, ErrMerge, ErrTransform, ErrProvider,
		ErrInvalid, ErrClosed, ErrTooLarge, ErrPanic, New("custom sentinel"),
	}
	for _, cause := range sentinels {
		t.Run(cause.Error(), func(t *testing.T) {
			if !errors.Is(cause, ErrFastConf) || errors.Is(ErrFastConf, cause) {
				t.Fatal("incorrect umbrella relationship")
			}
			wrapped := fmt.Errorf("context: %w", cause)
			if !errors.Is(wrapped, ErrFastConf) {
				t.Fatal("wrapping lost umbrella match")
			}
			for _, target := range sentinels {
				if errors.Is(wrapped, target) != (target == cause) {
					t.Errorf("errors.Is(%v, %v) should be %v", wrapped, target, target == cause)
				}
			}
		})
	}
}
