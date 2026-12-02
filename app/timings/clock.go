package timings

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// clockRefresh is how often the offset to the Redis clock is measured again.
const clockRefresh = 30 * time.Second

// Clock gives the time of the Redis server. Task timestamps are written by the server and
// by workers on other hosts: taken on each host's own clock, a host running ahead or
// behind would distort every duration computed from two of them. Workers already use the
// Redis clock; the server does too through a Clock.
//
// The offset to the local clock is measured with TIME and reused for clockRefresh, so
// Now costs no round trip. If TIME fails the last offset is kept (zero at first: the
// local clock).
type Clock struct {
	rdb redis.UniversalClient

	mu      sync.Mutex
	offset  time.Duration
	checked time.Time
}

// NewClock creates a Clock on rdb. A nil *Clock is valid and gives the local time.
func NewClock(rdb redis.UniversalClient) *Clock {
	return &Clock{rdb: rdb}
}

// Now returns the current time on the Redis clock.
func (c *Clock) Now() time.Time {
	local := time.Now()
	if c == nil || c.rdb == nil {
		return local
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.checked.IsZero() || local.Sub(c.checked) >= clockRefresh || local.Before(c.checked) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		before := time.Now()
		t, err := c.rdb.Time(ctx).Result()
		cancel()
		if err == nil {
			// The reply describes a moment between the request and its answer.
			rtt := time.Since(before)
			c.offset = t.Sub(before.Add(rtt / 2))
		}
		c.checked = local
	}
	return local.Add(c.offset)
}

var clocks sync.Map // redis.UniversalClient -> *Clock

// ClockFor returns the Clock shared by everything that uses rdb.
func ClockFor(rdb redis.UniversalClient) *Clock {
	if rdb == nil {
		return nil
	}
	if c, ok := clocks.Load(rdb); ok {
		return c.(*Clock)
	}
	c, _ := clocks.LoadOrStore(rdb, NewClock(rdb))
	return c.(*Clock)
}
