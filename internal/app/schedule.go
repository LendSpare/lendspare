package app

import (
	"time"

	"github.com/LendSpare/lendspare/internal/i18n"
)

// The owner's computing hours: jobs are taken only between From and Until, local time. Only
// claiming is gated - a running job finishes, and shared folders do not care.

// parseClock reads "HH:MM" as minutes after midnight.
func parseClock(s string) (int, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func clockText(minutes int) string {
	return time.Date(2000, 1, 1, minutes/60, minutes%60, 0, 0, time.UTC).Format("15:04")
}

// openAt: may a job be taken at t? With neither time set, always. From is included, Until is
// not, and a From later than Until crosses midnight. A damaged pair takes no work.
func (l computeLimits) openAt(t time.Time) bool {
	if l.From == "" && l.Until == "" {
		return true
	}
	from, ok1 := parseClock(l.From)
	until, ok2 := parseClock(l.Until)
	if !ok1 || !ok2 {
		return false
	}
	now := t.Hour()*60 + t.Minute()
	if from < until {
		return now >= from && now < until
	}
	return now >= from || now < until
}

func (l computeLimits) hoursText() string {
	return i18n.T("hours.between", "from", l.From, "until", l.Until)
}

// setHours saves the computing hours; two empty strings mean any time.
func (d *daemon) setHours(from, until string) error {
	if from != "" || until != "" {
		a, ok1 := parseClock(from)
		b, ok2 := parseClock(until)
		if !ok1 || !ok2 || a == b {
			return errBadLimit(i18n.T("hours.badTimes"))
		}
		from, until = clockText(a), clockText(b)
	}
	return d.mgr.setComputeHours(from, until)
}
