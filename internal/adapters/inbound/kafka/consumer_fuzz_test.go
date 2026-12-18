package kafka_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	kafkaconsumer "github.com/IQVO/product-content/internal/adapters/inbound/kafka"
	"github.com/IQVO/product-content/internal/application/readmodel"
	"github.com/IQVO/product-content/internal/domain/shared"
)

var fuzzTypes = []string{
	kafkaconsumer.TypeCatalogItemCreated,
	kafkaconsumer.TypeCatalogItemDiscontinued,
	"com.retailnetwork.commerce.offer-availability.catalogitem.CatalogItemRenamed",
	"CatalogItemCreated",
	"x." + kafkaconsumer.TypeCatalogItemCreated,
}

// fuzzEnvelope wraps ANY data bytes in a structured-mode CloudEvents 1.0 envelope. Bytes that are
// not JSON are carried as a JSON string, so the envelope itself is always valid (the id is
// prefixed: a blank CloudEvents id is not an event). It returns the message and the exact JSON
// that sits under `data`.
func fuzzEnvelope(typ, id string, data []byte) ([]byte, json.RawMessage, bool) {
	var payload json.RawMessage
	if json.Valid(data) {
		payload = data
	} else {
		quoted, err := json.Marshal(string(data))
		if err != nil {
			return nil, nil, false
		}
		payload = quoted
	}
	raw, err := json.Marshal(map[string]any{
		"specversion": "1.0", "id": "ev-" + id, "source": "/fuzz", "type": typ, "subject": "sku-1",
		"time": "2026-10-20T09:00:00Z", "datacontenttype": "application/json", "data": payload,
	})
	if err != nil {
		return nil, nil, false
	}
	return raw, payload, true
}

// FuzzConsumersHandleEventData: a valid CloudEvents envelope around ANY data never panics the
// consumer; with never-failing fakes the outcome is nil or the poison classification (never a bare
// retryable error), and the catalogue view changes exactly when the payload names a valid id of a
// handled type.
func FuzzConsumersHandleEventData(f *testing.F) {
	f.Add(uint8(0), "evt-1", []byte(`{"catalogItemId":"sku-1"}`))
	f.Add(uint8(1), "evt-2", []byte(`{"catalogItemId":"sku-1"}`))
	f.Add(uint8(0), "evt-3", []byte(`{"catalogItemId":"bad id!"}`))
	f.Add(uint8(1), "evt-4", []byte(`[1]`))
	f.Add(uint8(2), "evt-5", []byte(`null`))
	f.Add(uint8(0), "evt-6", []byte(`{"CATALOGITEMID":"sku-2"}`))
	f.Add(uint8(4), "evt-8", []byte(`{"catalogItemId":"sku-1"}`))
	f.Add(uint8(3), "evt-7", []byte{0xff, 0x00})
	f.Fuzz(func(t *testing.T, typeIdx uint8, id string, data []byte) {
		typ := fuzzTypes[int(typeIdx)%len(fuzzTypes)]
		raw, payload, ok := fuzzEnvelope(typ, id, data)
		if !ok {
			t.Skip()
		}
		r := newRig(t)
		err := r.consumer.HandleMessage(context.Background(), raw)
		checkEventDataOutcome(t, r, typ, payload, err)
	})
}

// checkEventDataOutcome is the oracle of FuzzConsumersHandleEventData.
func checkEventDataOutcome(t *testing.T, r *rig, typ string, payload json.RawMessage, err error) {
	t.Helper()
	var d struct {
		CatalogItemID string `json:"catalogItemId"`
	}
	decodes := json.Unmarshal(payload, &d) == nil
	handled := typ == kafkaconsumer.TypeCatalogItemCreated || typ == kafkaconsumer.TypeCatalogItemDiscontinued
	wantPoison := handled && (!decodes || !shared.ValidID(d.CatalogItemID))
	switch {
	case wantPoison && !errors.Is(err, kafkaconsumer.ErrPoison):
		t.Fatalf("type %q data %s: err = %v, want poison", typ, payload, err)
	case !wantPoison && err != nil:
		t.Fatalf("type %q data %s: HandleMessage returned %v", typ, payload, err)
	}
	if !handled {
		if c := r.store.Counts(); c.Items != 0 || c.Inbox != 0 {
			t.Fatalf("an unhandled type %q changed the read model: %+v", typ, c)
		}
		return
	}
	if wantPoison {
		return
	}
	want := readmodel.ItemActive
	if typ == kafkaconsumer.TypeCatalogItemDiscontinued {
		want = readmodel.ItemDiscontinued
	}
	got, getErr := r.store.Items().Get(context.Background(), d.CatalogItemID)
	if getErr != nil || got.State != want {
		t.Fatalf("a valid %q for %q left the item %+v (%v), want %s", typ, d.CatalogItemID, got, getErr, want)
	}
}

// FuzzConsumersHandleRawMessage: any bytes on the topic never panic the consumer and are never an
// error (a non-CloudEvent is logged and skipped).
func FuzzConsumersHandleRawMessage(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`not json`))
	f.Add([]byte{0x00, 0xff, '{'})
	f.Add([]byte(`{"event_id":"1","event_type":"CatalogItemCreated","catalogItemId":"sku-1"}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		r := newRig(t)
		if err := r.consumer.HandleMessage(context.Background(), raw); err != nil && !errors.Is(err, kafkaconsumer.ErrPoison) {
			t.Fatalf("HandleMessage returned %v for raw %q", err, raw)
		}
	})
}
