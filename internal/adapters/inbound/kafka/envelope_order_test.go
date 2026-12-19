package kafka_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	kafkaconsumer "github.com/IQVO/product-content/internal/adapters/inbound/kafka"
	"github.com/IQVO/product-content/internal/application/readmodel"
)

// envelopeDataFirst is a spec-valid structured-mode envelope whose members are in
// alphabetical order: `data` BEFORE `datacontenttype`.
func envelopeDataFirst(typ, data string) []byte {
	return []byte(fmt.Sprintf(`{"data":%s,"datacontenttype":"application/json","id":"ev-1",`+
		`"source":"/fuzz","specversion":"1.0","subject":"sku-1","time":"2026-10-20T09:00:00Z","type":%q}`, data, typ))
}

// TestDataOutsideFloat64IsNotADroppedEnvelope: a number outside float64 in `data` (JSON allows
// it) must not turn a valid CloudEvent into a skipped "not a CloudEvent", whatever the member
// order: a non-object `data` is poison, an object that names a valid id is applied.
func TestDataOutsideFloat64IsNotADroppedEnvelope(t *testing.T) {
	typ := kafkaconsumer.TypeCatalogItemCreated
	for _, data := range []string{`1E1000`, `-1E400`, `[1E1000]`} {
		r := newRig(t)
		if err := r.consumer.HandleMessage(context.Background(), envelopeDataFirst(typ, data)); !errors.Is(err, kafkaconsumer.ErrPoison) {
			t.Errorf("data %s: err = %v, want poison", data, err)
		}
	}

	r := newRig(t)
	raw := envelopeDataFirst(typ, `{"catalogItemId":"sku-9","weight":1E1000}`)
	if err := r.consumer.HandleMessage(context.Background(), raw); err != nil {
		t.Fatalf("a valid event with an out-of-range number in an ignored field: %v", err)
	}
	got, err := r.store.Items().Get(context.Background(), "sku-9")
	if err != nil || got.State != readmodel.ItemActive {
		t.Fatalf("item sku-9 = %+v (%v), want active", got, err)
	}
}

// TestNotAnEnvelopeIsStillSkipped: the member-order retry does not turn a message that is not
// a CloudEvent into one.
func TestNotAnEnvelopeIsStillSkipped(t *testing.T) {
	for _, raw := range []string{
		`{"data":1E1000}`,
		`{"data":{"catalogItemId":"sku-1"},"specversion":"0.3","id":"a","source":"/s","type":"t"}`,
		`[1E1000]`,
	} {
		r := newRig(t)
		if err := r.consumer.HandleMessage(context.Background(), []byte(raw)); err != nil {
			t.Errorf("%s: err = %v, want skipped (nil)", raw, err)
		}
	}
}
