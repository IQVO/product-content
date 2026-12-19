package category

import "testing"

// modelCoverage counts the outcomes a model test produced and the states it reached, so a
// TestProp...Coverage twin can assert the generators reach every command outcome and every
// non-initial state (Hughes, "How to Specify It!", section 4: test your generators). A nil
// *modelCoverage counts nothing, so the plain property and its coverage twin share one harness.
type modelCoverage struct {
	actions map[string]int
	states  map[string]int
}

func newModelCoverage() *modelCoverage {
	return &modelCoverage{actions: map[string]int{}, states: map[string]int{}}
}

func (c *modelCoverage) ran(outcome string) {
	if c != nil {
		c.actions[outcome]++
	}
}

func (c *modelCoverage) reached(state string) {
	if c != nil {
		c.states[state]++
	}
}

// require fails the test for every outcome or state that never happened.
func (c *modelCoverage) require(t *testing.T, outcomes, states []string) {
	t.Helper()
	for _, o := range outcomes {
		if c.actions[o] == 0 {
			t.Errorf("outcome %q never happened: %v", o, c.actions)
		}
	}
	for _, s := range states {
		if c.states[s] == 0 {
			t.Errorf("state %q never reached: %v", s, c.states)
		}
	}
	t.Logf("outcomes %v states %v", c.actions, c.states)
}
