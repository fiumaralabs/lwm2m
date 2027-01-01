package server

import "testing"

type nilPeer struct{ Peer }

// A registration that ends between its store commit and commit leaves nothing.
func TestSessionEndedBeforeCommit(t *testing.T) {
	var s sessions
	a, b := &nilPeer{}, &nilPeer{}
	s.begin("1")
	s.drop("1")
	s.commit("1", a)
	if s.has(a) || len(s.byReg) != 0 || len(s.count) != 0 {
		t.Errorf("kept %v %v", s.byReg, s.count)
	}
	s.begin("2")
	s.commit("2", a)
	s.begin("2") // an Update that fails
	s.abort("2")
	if !s.has(a) {
		t.Error("a failed Update ended the session")
	}
	s.begin("2")
	s.commit("2", b)
	if s.has(a) || !s.has(b) {
		t.Error("the session did not move")
	}
	s.begin("3") // a Register that fails
	s.abort("3")
	s.drop("2")
	if len(s.byReg) != 0 || len(s.count) != 0 {
		t.Errorf("kept %v %v", s.byReg, s.count)
	}
}
