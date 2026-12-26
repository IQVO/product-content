package errdesc_test

import (
	"errors"
	"testing"

	"github.com/IQVO/product-content/internal/application/errdesc"
)

func TestSafeStripsLineBreaks(t *testing.T) {
	if got := errdesc.Safe(errors.New("a\r\nb")); got != "ab" {
		t.Fatalf("Safe = %q", got)
	}
}
