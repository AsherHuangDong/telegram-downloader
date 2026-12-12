package telegram

import (
	"testing"
)

func TestSubmitCodeUsesCurrentLoginStage(t *testing.T) {
	sess := &loginSession{
		stage:  StagePhone,
		codeCh: make(chan string, 1),
		done:   make(chan struct{}),
	}
	m := &LoginManager{session: sess}

	if err := m.SubmitCode("12345"); err == nil {
		t.Fatal("SubmitCode accepted a code before the code stage")
	}

	sess.setStage(StageCode)
	if err := m.SubmitCode("12345"); err != nil {
		t.Fatalf("SubmitCode returned an error in the code stage: %v", err)
	}
	if got := <-sess.codeCh; got != "12345" {
		t.Fatalf("code channel received %q, want %q", got, "12345")
	}
}
