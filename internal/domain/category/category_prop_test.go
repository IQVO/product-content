package category

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/product-content/internal/domain/shared"
)

var (
	propIDs   = []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8"}
	propNames = []string{"Home", "Kitchen", "kitchen", "Bottles", "Garden", "Outdoor", "a/b", " padded", "", "Cups"}
)

type propNode struct{ parent, name string }

// treeModel is an independent restatement of the documented rules: ids are unique and valid,
// names are trimmed text without "/", siblings never share a name (case-insensitive), the tree is
// at most MaxDepth deep, a node never moves under itself, and every command bumps the version once.
type treeModel struct {
	tree    *Tree
	nodes   map[string]propNode
	version int64
	loaded  int64
	clock   time.Time
	updated time.Time
}

func (m *treeModel) has(id string) bool { _, ok := m.nodes[id]; return ok }

func (m *treeModel) depth(id string) int {
	d := 0
	for id != "" {
		d++
		id = m.nodes[id].parent
	}
	return d
}

func (m *treeModel) height(id string) int {
	h := 0
	for child, n := range m.nodes {
		if n.parent == id {
			h = max(h, m.height(child))
		}
	}
	return h + 1
}

func (m *treeModel) under(root, id string) bool {
	for ; id != ""; id = m.nodes[id].parent {
		if id == root {
			return true
		}
	}
	return false
}

func (m *treeModel) path(id string) string {
	var names []string
	for ; id != ""; id = m.nodes[id].parent {
		names = append(names, m.nodes[id].name)
	}
	slices.Reverse(names)
	return strings.Join(names, "/")
}

func (m *treeModel) siblingNamed(parent, name, except string) bool {
	for id, n := range m.nodes {
		if id != except && n.parent == parent && strings.EqualFold(n.name, name) {
			return true
		}
	}
	return false
}

func propValidName(name string) bool {
	return name != "" && name == strings.TrimSpace(name) && !strings.Contains(name, "/")
}

func (m *treeModel) tick() time.Time {
	m.clock = m.clock.Add(time.Minute)
	return m.clock
}

func (m *treeModel) expectOK(t *rapid.T, what string, events []shared.Event, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: unexpected error %v", what, err)
	}
	m.version++
	m.updated = m.clock
	m.wantTreeEvent(t, what, events)
}

func (m *treeModel) wantTreeEvent(t *rapid.T, what string, events []shared.Event) {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("%s raised %d events, want 1", what, len(events))
	}
	e, ok := events[0].(CategoryTreePublished)
	if !ok || e.AggregateVersion() != m.version || e.SubjectID() != TreeID || len(e.Categories) != len(m.nodes) {
		t.Fatalf("%s event = %+v, model version %d with %d categories", what, events[0], m.version, len(m.nodes))
	}
}

func (m *treeModel) expectRefused(t *rapid.T, what string, events []shared.Event, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || len(events) != 0 {
		t.Fatalf("%s: error = %v with %d events, want %v and none", what, err, len(events), want)
	}
}

func (m *treeModel) createError(id, parent, name string) error {
	_, exists := m.nodes[id]
	switch {
	case !shared.ValidID(id) || exists, !propValidName(name):
		return shared.ErrValidation
	case parent != "" && !m.has(parent):
		return ErrUnknownParent
	case m.depth(parent)+1 > MaxDepth:
		return ErrMaxDepth
	case m.siblingNamed(parent, name, ""):
		return ErrDuplicateSiblingName
	}
	return nil
}

func (m *treeModel) create(t *rapid.T) {
	id := rapid.SampledFrom(append(slices.Clone(propIDs), "bad id")).Draw(t, "id")
	parent := rapid.SampledFrom(append([]string{""}, propIDs...)).Draw(t, "parent")
	name := rapid.SampledFrom(propNames).Draw(t, "name")
	want := m.createError(id, parent, name)
	got, events, err := m.tree.CreateCategory(id, parent, name, m.tick())
	if want != nil {
		m.expectRefused(t, "CreateCategory", events, err, want)
		return
	}
	m.nodes[id] = propNode{parent, name}
	m.expectOK(t, "CreateCategory", events, err)
	if got.ID != id || got.ParentID != parent || got.Name != name || got.Path != m.path(id) {
		t.Fatalf("created %+v, model path %q", got, m.path(id))
	}
}

func (m *treeModel) moveError(id, parent string) error {
	n, ok := m.nodes[id]
	switch {
	case !ok:
		return ErrCategoryNotFound
	case parent != "" && !m.has(parent):
		return ErrUnknownParent
	case m.under(id, parent):
		return ErrCategoryCycle
	case m.depth(parent)+m.height(id) > MaxDepth:
		return ErrMaxDepth
	case m.siblingNamed(parent, n.name, id):
		return ErrDuplicateSiblingName
	}
	return nil
}

func (m *treeModel) move(t *rapid.T) {
	id := rapid.SampledFrom(propIDs).Draw(t, "id")
	parent := rapid.SampledFrom(append([]string{""}, propIDs...)).Draw(t, "parent")
	want := m.moveError(id, parent)
	got, events, err := m.tree.MoveCategory(id, parent, m.tick())
	if want != nil {
		m.expectRefused(t, "MoveCategory", events, err, want)
		return
	}
	n := m.nodes[id]
	n.parent = parent
	m.nodes[id] = n
	m.expectOK(t, "MoveCategory", events, err)
	if got.ParentID != parent || got.Path != m.path(id) {
		t.Fatalf("moved %+v, model path %q", got, m.path(id))
	}
}

func (m *treeModel) renameError(id, name string) error {
	n, ok := m.nodes[id]
	switch {
	case !ok:
		return ErrCategoryNotFound
	case !propValidName(name):
		return shared.ErrValidation
	case m.siblingNamed(n.parent, name, id):
		return ErrDuplicateSiblingName
	}
	return nil
}

func (m *treeModel) rename(t *rapid.T) {
	id := rapid.SampledFrom(propIDs).Draw(t, "id")
	name := rapid.SampledFrom(propNames).Draw(t, "name")
	want := m.renameError(id, name)
	got, events, err := m.tree.RenameCategory(id, name, m.tick())
	if want != nil {
		m.expectRefused(t, "RenameCategory", events, err, want)
		return
	}
	n := m.nodes[id]
	n.name = name
	m.nodes[id] = n
	m.expectOK(t, "RenameCategory", events, err)
	if got.Name != name || got.Path != m.path(id) {
		t.Fatalf("renamed %+v, model path %q", got, m.path(id))
	}
}

func (m *treeModel) republish(t *rapid.T) {
	events := m.tree.PublishCategoryTree(m.tick())
	m.expectOK(t, "PublishCategoryTree", events, nil)
}

func (m *treeModel) persist(*rapid.T) {
	m.tree.MarkPersisted()
	m.loaded = m.version
}

func (m *treeModel) checkCategory(t *rapid.T, c Category) {
	n, ok := m.nodes[c.ID]
	if !ok || c.ParentID != n.parent || c.Name != n.name || c.Path != m.path(c.ID) || !m.tree.Has(c.ID) {
		t.Fatalf("category %+v, model %+v path %q", c, n, m.path(c.ID))
	}
	if m.depth(c.ID) > MaxDepth {
		t.Fatalf("category %+v is deeper than %d", c, MaxDepth)
	}
	if c.ParentID != "" && !m.tree.Has(c.ParentID) {
		t.Fatalf("category %+v has no parent in the tree", c)
	}
}

func (m *treeModel) check(t *rapid.T) {
	tr := m.tree
	if tr.Version() != m.version || tr.LoadedVersion() != m.loaded || len(tr.Categories()) != len(m.nodes) || tr.ID() != TreeID {
		t.Fatalf("version %d loaded %d with %d categories, model %d loaded %d with %d", tr.Version(), tr.LoadedVersion(), len(tr.Categories()), m.version, m.loaded, len(m.nodes))
	}
	if m.version > 0 && !tr.UpdatedAt().Equal(m.updated) {
		t.Fatalf("updatedAt %v, model %v", tr.UpdatedAt(), m.updated)
	}
	listed := tr.Categories()
	for i, c := range listed {
		m.checkCategory(t, c)
		if i > 0 && (listed[i-1].Path > c.Path || listed[i-1].Path == c.Path && listed[i-1].ID >= c.ID) {
			t.Fatalf("categories out of order at %d: %+v then %+v", i, listed[i-1], c)
		}
	}
	if m.version > 0 {
		back, err := Restore(tr.Snapshot())
		if err != nil || !reflect.DeepEqual(back.Snapshot(), tr.Snapshot()) {
			t.Fatalf("the stored tree does not restore: %v", err)
		}
	}
}

// TestCategoryTreeModelProp: random create, move, rename and republish commands keep the tree
// equal to its model (paths, order, depth, unique sibling names, no cycle, one version per command);
// a refused command changes nothing and raises no event; the snapshot always restores.
func TestCategoryTreeModelProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := &treeModel{tree: NewTree(), nodes: map[string]propNode{}, clock: t0}
		t.Repeat(map[string]func(*rapid.T){
			"create": m.create, "create more": m.create, "move": m.move, "rename": m.rename,
			"republish": m.republish, "persist": m.persist, "": m.check,
		})
	})
}

// propSnapshot builds a snapshot from fuzz bytes: byte i names category i (id, parent, name).
func propSnapshot(data []byte, breakPath bool) Snapshot {
	cs := make([]Category, 0, len(data))
	for i, b := range data {
		c := Category{ID: propIDs[int(b)&7]}
		if p := int(b>>3) & 7; p != 7 {
			c.ParentID = propIDs[p]
		}
		c.Name = propNames[(int(b>>6)+i)%len(propNames)]
		cs = append(cs, c)
	}
	byID := map[string]Category{}
	for _, c := range cs {
		byID[c.ID] = c
	}
	for i := range cs {
		cs[i].Path = walkPath(byID, cs[i].ID)
		if breakPath && i == 0 {
			cs[i].Path += "x"
		}
	}
	return Snapshot{Categories: cs, Version: 1, UpdatedAt: t0}
}

// walkPath is the path a valid row has, or "?" for a row whose ancestry is broken or cyclic.
func walkPath(byID map[string]Category, id string) string {
	var names []string
	for range MaxDepth + 2 {
		c, ok := byID[id]
		if !ok {
			return "?"
		}
		names = append(names, c.Name)
		if id = c.ParentID; id == "" {
			slices.Reverse(names)
			return strings.Join(names, "/")
		}
	}
	return "?"
}

// snapshotViolation is the independent statement of what a stored tree must satisfy.
func snapshotViolation(s Snapshot) bool {
	byID := map[string]Category{}
	for _, c := range s.Categories {
		if !shared.ValidID(c.ID) || !propValidName(c.Name) {
			return true
		}
		if _, dup := byID[c.ID]; dup {
			return true
		}
		byID[c.ID] = c
	}
	for _, c := range s.Categories {
		path := walkPath(byID, c.ID)
		if path == "?" || strings.Count(path, "/")+1 > MaxDepth || c.Path != path {
			return true
		}
		for _, o := range s.Categories {
			if o.ID != c.ID && o.ParentID == c.ParentID && strings.EqualFold(o.Name, c.Name) {
				return true
			}
		}
	}
	return false
}

// FuzzRestoreCategoryTree: any snapshot either restores to a tree that satisfies every stored-tree
// rule (and restores again to itself) or is refused as an invalid snapshot; nothing panics and the
// verdict matches the independent statement of the rules.
func FuzzRestoreCategoryTree(f *testing.F) {
	f.Add([]byte{0x38, 0x39, 0x0a}, false)
	f.Add([]byte{0x00}, false)
	f.Add([]byte{0x08, 0x01}, false)
	f.Add([]byte{0x38, 0x38}, false)
	f.Add([]byte{0x38}, true)
	f.Add([]byte{0x38, 0x01, 0x0a, 0x13, 0x1c}, false)
	f.Add([]byte{}, false)
	f.Fuzz(func(t *testing.T, data []byte, breakPath bool) {
		if len(data) > 12 {
			t.Skip()
		}
		s := propSnapshot(data, breakPath)
		tr, err := Restore(s)
		if bad := snapshotViolation(s); bad {
			if !errors.Is(err, shared.ErrInvalidSnapshot) {
				t.Fatalf("snapshot %+v restored (err %v), want ErrInvalidSnapshot", s.Categories, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("snapshot %+v refused: %v", s.Categories, err)
		}
		back, err := Restore(tr.Snapshot())
		if err != nil || !reflect.DeepEqual(back.Snapshot(), tr.Snapshot()) {
			t.Fatalf("restore is not stable: %v", err)
		}
	})
}
