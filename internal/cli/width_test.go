package cli

import (
	"testing"
	"time"

	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

func TestAge(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{
		{0, "0s"}, {-time.Minute, "0s"}, {45 * time.Second, "45s"}, {12 * time.Minute, "12m"},
		{5 * time.Hour, "5h"}, {47 * time.Hour, "47h"}, {72 * time.Hour, "3d"},
	} {
		at := now.Add(-c.ago)
		if got := age(&at, now); got != c.want {
			t.Errorf("age(%v ago) = %q, want %q", c.ago, got, c.want)
		}
	}
	if got := age(nil, now); got != "-" {
		t.Errorf("age(nil) = %q", got)
	}
}

func TestClip(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"short", "short"},
		{"exactly-ten", "exactly-t…"},
		{"0123456789", "0123456789"},
		{"ünïcödé-nämé-lóng", "ünïcödé-n…"},
	} {
		if got := clip(c.in, 10); got != c.want {
			t.Errorf("clip(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestOpenText(t *testing.T) {
	yes, no := true, false
	o := func(key string, mandatory, disabled bool) broker.OpenAttribute {
		m, d := no, no
		if mandatory {
			m = yes
		}
		if disabled {
			d = yes
		}
		return broker.OpenAttribute{AttributeKey: key, IsMandatory: &m, IsDisabled: &d}
	}
	short := []broker.OpenAttribute{o("tags", false, false), o("tags", false, false), o("description", false, false)}
	if got := openText(short); got != "tags, description" {
		t.Errorf("short: %q", got)
	}
	long := []broker.OpenAttribute{o("a", false, false), o("b", false, false), o("c", false, false), o("d", false, false),
		o("e", false, false), o("f", false, false), o("g", false, false), o("a", false, false), o("cidr", true, false),
		o("gone", false, true)}
	if got, want := openText(long), "cidr (required), a, b, c, d, e, f, g"; got != want {
		t.Errorf("long:\n got %q\nwant %q", got, want)
	}
	wide := []broker.OpenAttribute{o("acceleratorCount", false, false), o("systemKeyAccess", false, false),
		o("interruptionBehavior", false, false), o("durationInHours", false, false), o("tags", false, false)}
	if got, want := openText(wide), "acceleratorCount, systemKeyAccess, interruptionBehavior, +2 more (-o json lists them)"; got != want {
		t.Errorf("long:\n got %q\nwant %q", got, want)
	}
}
