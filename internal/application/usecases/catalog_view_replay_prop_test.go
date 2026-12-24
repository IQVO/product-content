package usecases_test

import (
	"errors"
	"fmt"
	"testing"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/adapters/outbound/memory"
	"github.com/IQVO/product-content/internal/application/ports"
	"github.com/IQVO/product-content/internal/application/readmodel"
	"github.com/IQVO/product-content/internal/application/usecases"
)

type viewEvent struct {
	id, item    string
	discontinue bool
}

func applyViewEvents(t *rapid.T, events []viewEvent) *memory.Store {
	clock := memory.NewClock(t0)
	s := memory.NewStore(clock)
	c := usecases.Consumer{Deps: usecases.Deps{
		Contents: s.Contents(), Categories: s.Categories(), Items: s.Items(), Inbox: s.Inbox(), Outbox: s.Outbox(),
		UoW: s.UnitOfWork(), Clock: clock, IDs: &memory.SequentialIDs{},
	}}
	for _, e := range events {
		meta := usecases.Meta{EventID: e.id, Type: "type.A", At: t0}
		var err error
		if e.discontinue {
			err = c.ApplyCatalogItemDiscontinued(bg(), meta, usecases.CatalogItemDiscontinued{CatalogItemID: e.item})
		} else {
			err = c.ApplyCatalogItemCreated(bg(), meta, usecases.CatalogItemCreated{CatalogItemID: e.item})
		}
		if err != nil {
			t.Fatalf("apply %+v: %v", e, err)
		}
	}
	return s
}

// viewState reads the catalogue view of one item ("" when the view does not know it).
func viewState(t *rapid.T, s *memory.Store, item string) readmodel.ItemState {
	it, err := s.Items().Get(bg(), item)
	if errors.Is(err, ports.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatalf("get %s: %v", item, err)
	}
	return it.State
}

// TestCatalogItemViewReplayProp (class C, replay): CatalogItemView is a function of the SET of
// consumed events: an item is DISCONTINUED when any CatalogItemDiscontinued for it arrived, ACTIVE
// when only CatalogItemCreated did, unknown otherwise (a discontinued item is never revived, ADR
// 0003). So replaying the stream in another order, or with redelivered CloudEvents ids, gives the
// same view and claims each id once.
func TestCatalogItemViewReplayProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		items := []string{"item-1", "item-2", "item-3"}
		n := rapid.IntRange(0, 12).Draw(t, "events")
		events := make([]viewEvent, 0, n*2)
		want := map[string]readmodel.ItemState{}
		for i := range n {
			e := viewEvent{id: fmt.Sprintf("ev-%d", i), item: rapid.SampledFrom(items).Draw(t, "item"), discontinue: rapid.Bool().Draw(t, "discontinue")}
			events = append(events, e)
			switch {
			case e.discontinue:
				want[e.item] = readmodel.ItemDiscontinued
			case want[e.item] == "":
				want[e.item] = readmodel.ItemActive
			}
		}
		for _, i := range rapid.SliceOfN(rapid.IntRange(0, max(n-1, 0)), 0, n).Draw(t, "redelivered") {
			events = append(events, events[i])
		}
		inOrder := applyViewEvents(t, events)
		shuffled := applyViewEvents(t, rapid.Permutation(events).Draw(t, "order"))
		for _, item := range items {
			if a, b := viewState(t, inOrder, item), viewState(t, shuffled, item); a != want[item] || b != want[item] {
				t.Fatalf("%s: in order %q, shuffled %q, want %q", item, a, b, want[item])
			}
		}
		if a, b := inOrder.Counts().Inbox, shuffled.Counts().Inbox; a != n || b != n {
			t.Fatalf("inbox claimed %d and %d ids, want %d", a, b, n)
		}
	})
}
