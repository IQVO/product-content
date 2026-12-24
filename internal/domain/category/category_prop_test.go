package category

import (
	"errors"
	"fmt"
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
	cov     *modelCoverage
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

// tick moves the model clock by a minute and a sub-microsecond step and hands the command the
// instant in another zone: the tree must store it in UTC at microsecond precision.
func (m *treeModel) tick() time.Time {
	m.clock = m.clock.Add(time.Minute + 789*time.Nanosecond)
	return m.clock.In(time.FixedZone("UTC-3", -3*60*60))
}

func (m *treeModel) expectOK(t *rapid.T, what string, events []shared.Event, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: unexpected error %v", what, err)
	}
	m.version++
	m.updated = m.clock.UTC().Truncate(time.Microsecond)
	m.cov.ran(what + ":ok")
	m.wantTreeEvent(t, what, events)
}

// listing is the model's tree as the aggregate must list it: every node with the path built from
// the model's names, ordered by path, then id (the documented order).
func (m *treeModel) listing() []Category {
	out := make([]Category, 0, len(m.nodes))
	for id, n := range m.nodes {
		out = append(out, Category{ID: id, ParentID: n.parent, Name: n.name, Path: m.path(id)})
	}
	slices.SortFunc(out, func(a, b Category) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// errLabel names a refusal for the coverage counters.
func errLabel(err error) string {
	for _, e := range []struct {
		err  error
		name string
	}{
		{shared.ErrValidation, "invalid"}, {ErrUnknownParent, "unknown-parent"}, {ErrMaxDepth, "max-depth"},
		{ErrDuplicateSiblingName, "duplicate"}, {ErrCategoryNotFound, "not-found"}, {ErrCategoryCycle, "cycle"},
	} {
		if errors.Is(err, e.err) {
			return e.name
		}
	}
	return "other"
}

func (m *treeModel) wantTreeEvent(t *rapid.T, what string, events []shared.Event) {
	t.Helper()
	if len(events) != 1 {
		t.Fatalf("%s raised %d events, want 1", what, len(events))
	}
	e, ok := events[0].(CategoryTreePublished)
	if !ok || e.AggregateVersion() != m.version || e.SubjectID() != TreeID || e.TreeID != TreeID ||
		!e.OccurredAt().Equal(m.updated) || e.EventName() != "CategoryTreePublished" || !slices.Equal(e.Categories, m.listing()) {
		t.Fatalf("%s event = %+v, model version %d at %v with %+v", what, events[0], m.version, m.updated, m.listing())
	}
	// The event goes to the outbox: writing through its list never reaches the tree.
	if len(e.Categories) > 0 {
		e.Categories[0].Name = "mutated through the event"
	}
}

func (m *treeModel) expectRefused(t *rapid.T, what string, events []shared.Event, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || len(events) != 0 {
		t.Fatalf("%s: error = %v with %d events, want %v and none", what, err, len(events), want)
	}
	m.cov.ran(what + ":" + errLabel(want))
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
	m.doCreate(t, id, parent, rapid.SampledFrom(propNames).Draw(t, "name"))
}

func (m *treeModel) doCreate(t *rapid.T, id, parent, name string) {
	want := m.createError(id, parent, name)
	got, events, err := m.tree.CreateCategory(id, parent, name, m.tick())
	if want != nil {
		m.expectRefused(t, "CreateCategory", events, err, want)
		return
	}
	m.nodes[id] = propNode{parent, name}
	m.expectOK(t, "CreateCategory", events, err)
	if want := (Category{ID: id, ParentID: parent, Name: name, Path: m.path(id)}); got != want {
		t.Fatalf("created %+v, want %+v", got, want)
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
	m.doMove(t, id, rapid.SampledFrom(append([]string{""}, propIDs...)).Draw(t, "parent"))
}

func (m *treeModel) doMove(t *rapid.T, id, parent string) {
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
	if want := (Category{ID: id, ParentID: parent, Name: n.name, Path: m.path(id)}); got != want {
		t.Fatalf("moved %+v, want %+v", got, want)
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
	m.doRename(t, id, rapid.SampledFrom(propNames).Draw(t, "name"))
}

func (m *treeModel) doRename(t *rapid.T, id, name string) {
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
	if want := (Category{ID: id, ParentID: n.parent, Name: name, Path: m.path(id)}); got != want {
		t.Fatalf("renamed %+v, want %+v", got, want)
	}
}

// ids lists the model's categories in id order (map order is random; draws must be stable).
func (m *treeModel) ids() []string {
	out := make([]string, 0, len(m.nodes))
	for id := range m.nodes {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// grow creates a fresh category under the deepest one (or under a drawn one), through the same
// checked helper: the uniform draws above rarely build a chain MaxDepth deep, so the max-depth
// refusals would hardly ever be exercised.
func (m *treeModel) grow(t *rapid.T) {
	fresh := slices.IndexFunc(propIDs, func(id string) bool { return !m.has(id) })
	if fresh < 0 {
		return
	}
	parent := ""
	for _, id := range m.ids() {
		if m.depth(id) > m.depth(parent) {
			parent = id
		}
	}
	if ids := m.ids(); len(ids) > 0 && rapid.Bool().Draw(t, "drawnParent") {
		parent = rapid.SampledFrom(ids).Draw(t, "parent")
	}
	m.doCreate(t, propIDs[fresh], parent, rapid.SampledFrom([]string{"Home", "Garden", "Cups", "Outdoor"}).Draw(t, "name"))
}

// collide renames a category to another one's name (case flipped) or moves it next to a category
// with the same name: anchored on the model, so the duplicate-sibling refusals of rename and move
// (and the cycle and depth refusals of a move into a subtree) happen often enough to be checked.
func (m *treeModel) collide(t *rapid.T) {
	ids := m.ids()
	if len(ids) < 2 {
		return
	}
	a := rapid.SampledFrom(ids).Draw(t, "a")
	if rapid.Bool().Draw(t, "rename") {
		b := m.nodes[rapid.SampledFrom(ids).Draw(t, "b")].name
		m.doRename(t, a, swapCase(b))
		return
	}
	same := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return id == a || !strings.EqualFold(m.nodes[id].name, m.nodes[a].name)
	})
	if len(same) == 0 || rapid.IntRange(0, 3).Draw(t, "anyTarget") == 0 {
		m.doMove(t, a, rapid.SampledFrom(ids).Draw(t, "target"))
		return
	}
	m.doMove(t, a, m.nodes[rapid.SampledFrom(same).Draw(t, "b")].parent)
}

// swapCase flips the case of the first letter: the same name for the sibling rule.
func swapCase(name string) string {
	if name == "" {
		return name
	}
	first := name[:1]
	if up := strings.ToUpper(first); up != first {
		return up + name[1:]
	}
	return strings.ToLower(first) + name[1:]
}

func (m *treeModel) republish(t *rapid.T) {
	events := m.tree.PublishCategoryTree(m.tick())
	m.expectOK(t, "PublishCategoryTree", events, nil)
}

func (m *treeModel) persist(*rapid.T) {
	m.tree.MarkPersisted()
	m.loaded = m.version
	m.cov.ran("persist")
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
	m.checkAliasing()
	listed := tr.Categories()
	if !slices.Equal(listed, m.listing()) {
		t.Fatalf("categories = %+v\nmodel      = %+v", listed, m.listing())
	}
	for i, c := range listed {
		m.checkCategory(t, c)
		if i > 0 && (listed[i-1].Path > c.Path || listed[i-1].Path == c.Path && listed[i-1].ID >= c.ID) {
			t.Fatalf("categories out of order at %d: %+v then %+v", i, listed[i-1], c)
		}
	}
	if m.version > 0 {
		m.checkRestore(t)
	}
	m.reach()
}

// checkAliasing writes through every list the tree hands out (Categories, Snapshot); check then
// proves the tree kept its own copy.
func (m *treeModel) checkAliasing() {
	if listed := m.tree.Categories(); len(listed) > 0 {
		listed[0].Path = "mutated/through/Categories"
	}
	if s := m.tree.Snapshot(); len(s.Categories) > 0 {
		s.Categories[0].Name = "mutated through Snapshot"
	}
}

// checkRestore: the stored tree restores to the same tree, also when its instant comes back in
// another zone, and the restored tree does not share the row's list.
func (m *treeModel) checkRestore(t *rapid.T) {
	want := m.tree.Snapshot()
	row := m.tree.Snapshot()
	row.UpdatedAt = row.UpdatedAt.In(time.FixedZone("UTC+5", 5*60*60))
	back, err := Restore(row)
	if err != nil {
		t.Fatalf("the stored tree does not restore: %v", err)
	}
	if len(row.Categories) > 0 {
		row.Categories[0].Name = "mutated after Restore"
	}
	if got := back.Snapshot(); !reflect.DeepEqual(got, want) || back.LoadedVersion() != m.version {
		t.Fatalf("restored %+v (loaded %d)\nwant     %+v", got, back.LoadedVersion(), want)
	}
}

func (m *treeModel) reach() {
	deepest := 0
	for id := range m.nodes {
		deepest = max(deepest, m.depth(id))
	}
	if deepest > 1 {
		m.cov.reached(fmt.Sprintf("depth %d", deepest))
	}
	if len(m.nodes) >= 5 {
		m.cov.reached("5+ categories")
	}
}

func runTreeModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := &treeModel{tree: NewTree(), cov: cov, nodes: map[string]propNode{}, clock: t0}
		t.Repeat(map[string]func(*rapid.T){
			"create": m.create, "create more": m.create, "move": m.move, "rename": m.rename,
			"republish": m.republish, "persist": m.persist, "grow": m.grow, "grow more": m.grow, "collide": m.collide,
			"": m.check,
		})
	})
}

// TestCategoryTreeModelProp: random create, move, rename and republish commands (legal and illegal)
// keep the tree equal to its model (paths, order, depth, unique sibling names, no cycle, one version
// per command); every command raises exactly the CategoryTreePublished the model predicts (version,
// instant, the whole ordered tree); a refused command changes nothing and raises no event; the
// snapshot restores (also re-zoned) and no list the tree hands out shares its state.
func TestCategoryTreeModelProp(t *testing.T) { runTreeModel(t, nil) }

// TestCategoryTreeModelPropCoverage: the generators reach every command outcome (each refusal
// kind included) and a tree four levels deep at rapid's default 100 checks.
func TestCategoryTreeModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runTreeModel(t, cov)
	cov.require(t, []string{
		"CreateCategory:ok", "CreateCategory:invalid", "CreateCategory:unknown-parent", "CreateCategory:max-depth",
		"CreateCategory:duplicate", "MoveCategory:ok", "MoveCategory:not-found", "MoveCategory:unknown-parent",
		"MoveCategory:cycle", "MoveCategory:max-depth", "MoveCategory:duplicate", "RenameCategory:ok",
		"RenameCategory:not-found", "RenameCategory:invalid", "RenameCategory:duplicate", "PublishCategoryTree:ok", "persist",
	}, []string{"depth 2", "depth 3", "depth 4", "5+ categories"})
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
