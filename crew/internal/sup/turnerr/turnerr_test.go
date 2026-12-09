package turnerr

import (
	"testing"
	"time"

	"github.com/noamsto/dispatcher/crew/internal/sup/event"
)

func TestClassify(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)

	t.Run("429 no reset no delay", func(t *testing.T) {
		got := Classify(event.Fault{Status: 429}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
		if !got.Wait.IsZero() {
			t.Errorf("Wait = %v, want zero", got.Wait)
		}
	})

	t.Run("429 delay without reset", func(t *testing.T) {
		got := Classify(event.Fault{Status: 429, Delay: 2 * time.Second}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
		if !got.Wait.IsZero() {
			t.Errorf("Wait = %v, want zero", got.Wait)
		}
	})

	t.Run("429 reset after now", func(t *testing.T) {
		reset := now.Add(time.Minute)
		got := Classify(event.Fault{Status: 429, Reset: reset}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
		if !got.Wait.Equal(reset) {
			t.Errorf("Wait = %v, want %v", got.Wait, reset)
		}
	})

	t.Run("529", func(t *testing.T) {
		got := Classify(event.Fault{Status: 529}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("429 after max episodes", func(t *testing.T) {
		got := Classify(event.Fault{Status: 429}, 3, now)
		if got.Kind != Quota || got.Class != "rate_limit" {
			t.Errorf("Kind = %q Class = %q, want quota rate_limit", got.Kind, got.Class)
		}
	})

	t.Run("credit balance", func(t *testing.T) {
		got := Classify(event.Fault{Status: 400, Text: "Credit balance is too low"}, 0, now)
		if got.Kind == Retry {
			t.Errorf("Kind = retry, want quota")
		}
		if got.Kind != Quota || got.Class != "credit" {
			t.Errorf("Kind = %q Class = %q, want quota credit", got.Kind, got.Class)
		}
	})

	t.Run("plan limit", func(t *testing.T) {
		got := Classify(event.Fault{Text: "plan limit"}, 0, now)
		if got.Kind != Quota || got.Class != "usage" {
			t.Errorf("Kind = %q Class = %q, want quota usage", got.Kind, got.Class)
		}
	})

	t.Run("session limit", func(t *testing.T) {
		got := Classify(event.Fault{Text: "session limit"}, 0, now)
		if got.Kind != Quota || got.Class != "session" {
			t.Errorf("Kind = %q Class = %q, want quota session", got.Kind, got.Class)
		}
	})

	t.Run("401", func(t *testing.T) {
		got := Classify(event.Fault{Status: 401, Text: "anything"}, 0, now)
		if got.Kind != Auth {
			t.Errorf("Kind = %q, want %q", got.Kind, Auth)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		got := Classify(event.Fault{Text: "unauthorized"}, 0, now)
		if got.Kind != Auth {
			t.Errorf("Kind = %q, want %q", got.Kind, Auth)
		}
	})

	t.Run("five hour", func(t *testing.T) {
		got := Classify(event.Fault{RateType: "five_hour", Text: "rejected"}, 0, now)
		if got.Kind != Quota || got.Class != "five_hour" {
			t.Errorf("Kind = %q Class = %q, want quota five_hour", got.Kind, got.Class)
		}
	})

	t.Run("rate limit error", func(t *testing.T) {
		got := Classify(event.Fault{Text: "rate_limit_error"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("overloaded", func(t *testing.T) {
		got := Classify(event.Fault{Text: "overloaded"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("boom", func(t *testing.T) {
		got := Classify(event.Fault{Text: "boom"}, 0, now)
		if got.Kind != None {
			t.Errorf("Kind = %q, want %q", got.Kind, None)
		}
	})

	t.Run("429 rate limited", func(t *testing.T) {
		got := Classify(event.Fault{Text: "429 rate limited"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("429 colon", func(t *testing.T) {
		got := Classify(event.Fault{Text: "429: slow down"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("503 Service Unavailable", func(t *testing.T) {
		got := Classify(event.Fault{Text: "503 Service Unavailable"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("rate limit mixed case", func(t *testing.T) {
		got := Classify(event.Fault{Text: "Rate_Limit"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("overloaded mixed case", func(t *testing.T) {
		got := Classify(event.Fault{Text: "Overloaded"}, 0, now)
		if got.Kind != Retry {
			t.Errorf("Kind = %q, want %q", got.Kind, Retry)
		}
	})

	t.Run("429 later in the line", func(t *testing.T) {
		got := Classify(event.Fault{Text: "see 429 later"}, 0, now)
		if got.Kind != None {
			t.Errorf("Kind = %q, want %q", got.Kind, None)
		}
	})

	t.Run("429 credit balance stays quota", func(t *testing.T) {
		got := Classify(event.Fault{Text: "429 credit balance"}, 0, now)
		if got.Kind != Quota || got.Class != "credit" {
			t.Errorf("Kind = %q Class = %q, want quota credit", got.Kind, got.Class)
		}
	})
}

func TestDetail(t *testing.T) {
	if got := Detail("claude", Action{Kind: Quota, Class: "rate_limit", Reason: "x"}); got != "quota: claude rate_limit: x" {
		t.Errorf("Detail = %q, want %q", got, "quota: claude rate_limit: x")
	}
	if got := Detail("pi", Action{Kind: Auth, Reason: "y"}); got != "auth: pi: y" {
		t.Errorf("Detail = %q, want %q", got, "auth: pi: y")
	}
}
