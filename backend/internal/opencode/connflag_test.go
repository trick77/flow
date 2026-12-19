package opencode

import "testing"

// A registration that answers after a newer connect cleared the flag must not set it for that connect: before, the
// answer read the count, the connect came in between, and the answer's store then marked the new connect registered.
func TestConnFlag_lateAnswerSetsNothing(t *testing.T) {
	var f connFlag
	old := f.connect()
	newer := f.connect()
	f.answered(old)
	if f.Load() {
		t.Fatal("an answer of an older connect set the flag of the newer one")
	}
	f.answered(newer)
	if !f.Load() {
		t.Fatal("the current connect's answer did not set the flag")
	}
	f.connect()
	if f.Load() {
		t.Fatal("a connect did not clear the flag")
	}
	f.set()
	if !f.Load() {
		t.Fatal("set did not set the flag of the current connect")
	}
}
