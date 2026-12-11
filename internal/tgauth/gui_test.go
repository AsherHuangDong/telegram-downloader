package tgauth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

func TestReceiveReturnsValue(t *testing.T) {
	ch := make(chan string, 1)
	ch <- "  +8613800000000  "

	got, err := receive(context.Background(), ch, "phone number")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "+8613800000000" {
		t.Fatalf("got %q, want trimmed value", got)
	}
}

func TestReceiveNilChannel(t *testing.T) {
	if _, err := receive(context.Background(), nil, "phone number"); err == nil {
		t.Fatal("expected error for nil channel")
	}
}

func TestReceiveClosedChannel(t *testing.T) {
	ch := make(chan string)
	close(ch)

	if _, err := receive(context.Background(), ch, "phone number"); err == nil {
		t.Fatal("expected error for closed channel")
	}
}

func TestReceiveEmptyValue(t *testing.T) {
	ch := make(chan string, 1)
	ch <- "   "

	if _, err := receive(context.Background(), ch, "phone number"); err == nil {
		t.Fatal("expected error for empty value")
	}
}

func TestReceiveRespectsContextCancel(t *testing.T) {
	ch := make(chan string) // 永不写入
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := receive(ctx, ch, "phone number")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want context.DeadlineExceeded", err)
	}
}

func TestSignUpNotSupported(t *testing.T) {
	a := &Authenticator{}
	if _, err := a.SignUp(context.Background()); err == nil {
		t.Fatal("expected sign up to be rejected")
	}
}

func TestAcceptTermsOfService(t *testing.T) {
	a := &Authenticator{}
	err := a.AcceptTermsOfService(context.Background(), tg.HelpTermsOfService{})
	if err == nil {
		t.Fatal("expected SignUpRequired error")
	}
}
