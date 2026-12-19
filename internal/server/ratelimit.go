package server

import (
	"sync"
	"time"
)

const loginFailureWindow = 15 * time.Minute

// loginLimiter zählt Fehlversuche pro Schlüssel (IP und Benutzername).
type loginEntry struct {
	Failures     int
	BlockedUntil time.Time
	LastSeen     time.Time
}

type loginLimiter struct {
	mu          sync.Mutex
	entries     map[string]*loginEntry
	maxFailures int
	block       time.Duration
	now         func() time.Time
}

func newLoginLimiter(maxFailures int, block time.Duration, now func() time.Time) *loginLimiter {
	return &loginLimiter{
		entries:     make(map[string]*loginEntry),
		maxFailures: maxFailures,
		block:       block,
		now:         now,
	}
}

// Blocked meldet, ob der Schlüssel gerade warten muss.
func (l *loginLimiter) Blocked(key string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[key]
	if !ok {
		return 0, false
	}
	now := l.now()
	if !e.BlockedUntil.IsZero() {
		if now.Before(e.BlockedUntil) {
			return e.BlockedUntil.Sub(now), true
		}
		delete(l.entries, key)
		return 0, false
	}
	if now.Sub(e.LastSeen) > loginFailureWindow {
		delete(l.entries, key)
		return 0, false
	}
	return 0, false
}

// Fail zählt einen Fehlversuch. Nach maxFailures Versuchen beginnt die Wartezeit.
func (l *loginLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.entries) >= 10000 {
		for k, e := range l.entries {
			blocked := now.Before(e.BlockedUntil)
			if !blocked && now.Sub(e.LastSeen) > loginFailureWindow {
				delete(l.entries, k)
			}
		}
		if len(l.entries) >= 20000 {
			l.entries = make(map[string]*loginEntry)
		}
	}
	e, ok := l.entries[key]
	if !ok {
		e = &loginEntry{}
		l.entries[key] = e
	}
	if now.Sub(e.LastSeen) > loginFailureWindow {
		e.Failures = 0
	}
	e.Failures++
	e.LastSeen = now
	if e.Failures >= l.maxFailures {
		e.Failures = 0
		e.BlockedUntil = now.Add(l.block)
	}
}

// Reset löscht die Fehlversuche nach einer erfolgreichen Anmeldung.
func (l *loginLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

type uploadBucket struct {
	tokens float64
	last   time.Time
}

// uploadLimiter ist ein einfaches Token-Bucket-Limit für Uploads.
type uploadLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*uploadBucket
	rate     float64 // Token pro Sekunde
	burst    float64
	now      func() time.Time
	lastScan time.Time
}

func newUploadLimiter(perMinute float64, burst int, now func() time.Time) *uploadLimiter {
	return &uploadLimiter{
		buckets: make(map[string]*uploadBucket),
		rate:    perMinute / 60,
		burst:   float64(burst),
		now:     now,
	}
}

// Allow entnimmt ein Token. Wenn keins frei ist, liefert es eine Wartezeit.
func (l *uploadLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastScan) > 10*time.Minute && len(l.buckets) > 1000 {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastScan = now
	}
	if len(l.buckets) >= 20000 {
		l.buckets = make(map[string]*uploadBucket)
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &uploadBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	if l.rate <= 0 {
		return false, time.Minute
	}
	wait := time.Duration((1-b.tokens)/l.rate*float64(time.Second)) + time.Second
	if wait < time.Second {
		wait = time.Second
	}
	return false, wait
}
