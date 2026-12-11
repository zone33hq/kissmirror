// Package config loads the configuration: embedded defaults, the user's
// file merged over them, presets expanded, everything validated.
package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Size is a number of bytes. In YAML it is a bare number of bytes, or a
// number followed by KiB, MiB, GiB or TiB.
type Size int64

var sizeUnits = []struct {
	suffix string
	factor int64
}{
	{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1},
}

// ParseSize parses "0", "1024", "500GiB" or "1.5TiB".
func ParseSize(s string) (Size, error) {
	t := strings.TrimSpace(s)
	factor := int64(1)
	for _, u := range sizeUnits {
		if rest, ok := strings.CutSuffix(t, u.suffix); ok {
			factor, t = u.factor, strings.TrimSpace(rest)
			break
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f*float64(factor) >= math.MaxInt64 {
		return 0, fmt.Errorf("invalid size %q (use a number of bytes, or KiB, MiB, GiB, TiB)", s)
	}
	return Size(f * float64(factor)), nil
}

// String prints the size with the largest unit that divides it exactly.
func (s Size) String() string {
	for _, u := range sizeUnits[:4] {
		if s != 0 && int64(s)%u.factor == 0 {
			return strconv.FormatInt(int64(s)/u.factor, 10) + u.suffix
		}
	}
	return strconv.FormatInt(int64(s), 10)
}

func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseSize(n.Value)
	if err != nil {
		return err
	}
	*s = v
	return nil
}

func (s Size) MarshalYAML() (any, error) { return s.String(), nil }

// MinFree is the free-space threshold: a percentage of the filesystem or a
// size. At most one of the two fields is set.
type MinFree struct {
	Percent float64
	Bytes   Size
}

// ParseMinFree parses "5%" or a size.
func ParseMinFree(s string) (MinFree, error) {
	t := strings.TrimSpace(s)
	if p, ok := strings.CutSuffix(t, "%"); ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || math.IsNaN(f) || f < 0 || f >= 100 {
			return MinFree{}, fmt.Errorf("invalid percentage %q (from 0 to under 100)", s)
		}
		return MinFree{Percent: f}, nil
	}
	b, err := ParseSize(t)
	if err != nil {
		return MinFree{}, fmt.Errorf("invalid min_free %q (use a percentage such as 5%%, or a size)", s)
	}
	return MinFree{Bytes: b}, nil
}

// Threshold returns the number of bytes that must stay free on a
// filesystem of the given total size.
func (m MinFree) Threshold(total uint64) uint64 {
	if m.Percent > 0 {
		return uint64(float64(total) * m.Percent / 100)
	}
	return uint64(m.Bytes)
}

func (m MinFree) String() string {
	if m.Percent > 0 {
		return strconv.FormatFloat(m.Percent, 'f', -1, 64) + "%"
	}
	return m.Bytes.String()
}

func (m *MinFree) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseMinFree(n.Value)
	if err != nil {
		return err
	}
	*m = v
	return nil
}

func (m MinFree) MarshalYAML() (any, error) { return m.String(), nil }

// TTL is how long a revalidated object stays fresh. Forever never rechecks.
type TTL struct {
	D       time.Duration
	Forever bool
}

// ParseTTL parses a Go duration such as "30s", or "forever".
func ParseTTL(s string) (TTL, error) {
	t := strings.TrimSpace(s)
	if t == "forever" {
		return TTL{Forever: true}, nil
	}
	d, err := time.ParseDuration(t)
	if err != nil || d < 0 {
		return TTL{}, fmt.Errorf("invalid ttl %q (use a duration such as 30s, 10m or 24h, or \"forever\")", s)
	}
	return TTL{D: d}, nil
}

// Fresh reports whether an object last confirmed at checkedAt is still
// fresh. A zero checkedAt is never fresh, not even with "forever": that is
// how `admin invalidate` forces a recheck, by zeroing checked_at.
func (t TTL) Fresh(checkedAt, now time.Time) bool {
	if checkedAt.IsZero() {
		return false
	}
	return t.Forever || now.Sub(checkedAt) < t.D
}

func (t TTL) String() string {
	if t.Forever {
		return "forever"
	}
	return t.D.String()
}

func (t *TTL) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseTTL(n.Value)
	if err != nil {
		return err
	}
	*t = v
	return nil
}

func (t TTL) MarshalYAML() (any, error) { return t.String(), nil }

// Duration is a non-negative time.Duration with a YAML form such as "10m".
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(strings.TrimSpace(n.Value))
	if err != nil || v < 0 {
		return fmt.Errorf("invalid duration %q (use a duration such as 30s, 10m or 24h)", n.Value)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// ClockTime is a local time of day, "HH:MM".
type ClockTime struct {
	Hour, Minute int
}

// ParseClockTime parses "03:00".
func ParseClockTime(s string) (ClockTime, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return ClockTime{}, fmt.Errorf("invalid time %q (use HH:MM)", s)
	}
	return ClockTime{Hour: t.Hour(), Minute: t.Minute()}, nil
}

func (c ClockTime) String() string { return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute) }

func (c *ClockTime) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseClockTime(n.Value)
	if err != nil {
		return err
	}
	*c = v
	return nil
}

func (c ClockTime) MarshalYAML() (any, error) { return c.String(), nil }
