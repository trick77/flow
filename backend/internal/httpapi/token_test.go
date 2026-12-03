package httpapi

import (
	"context"
	"testing"
)

func TestViaToken(t *testing.T) {
	if ViaToken(context.Background()) {
		t.Error("an unmarked context is via token")
	}
	if !ViaToken(WithToken(context.Background())) {
		t.Error("a marked context is not via token")
	}
}
