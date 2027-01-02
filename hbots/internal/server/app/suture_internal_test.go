package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// stripCancelErr is a tiny pure error-tree transform; its wrapped versus joined
// error distinctions are impractical to induce through the public server API.
func TestStripCancelErr(t *testing.T) {
	realErr := errors.New("plugin close failed")
	wrappedCancel := fmt.Errorf("custom timeout: %w", context.Canceled)

	if got := stripCancelErr(nil, context.Canceled); got != nil {
		t.Fatalf("nil => %v, want nil", got)
	}
	if got := stripCancelErr(context.Canceled, context.Canceled); got != nil {
		t.Fatalf("exact cancel => %v, want nil", got)
	}
	if got := stripCancelErr(errors.Join(context.Canceled, realErr), context.Canceled); !errors.Is(got, realErr) || errors.Is(got, context.Canceled) {
		t.Fatalf("join(cancel, real) => %v, want only realErr", got)
	}
	nested := errors.Join(context.Canceled, errors.Join(context.DeadlineExceeded, realErr))
	if got := stripCancelErr(nested, context.Canceled, context.DeadlineExceeded); !errors.Is(got, realErr) || errors.Is(got, context.Canceled) || errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("nested => %v, want only realErr", got)
	}
	if got := stripCancelErr(wrappedCancel, context.Canceled); !errors.Is(got, wrappedCancel) {
		t.Fatalf("wrappedCancel should be retained, got %v", got)
	}
}
