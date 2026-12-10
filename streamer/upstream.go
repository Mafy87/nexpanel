package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
)

// statusErr: the source answered with an HTTP error (Retry-After kept for 429 / 503)
type statusErr struct {
	code int
	wait time.Duration
}

func (e *statusErr) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

// refusal: the source refuses the channel (401 / 403: an expired address or token) since when (unix), cleared by the
// next piece it gives; in the channel's stats (xaapi source_error) for the scripts that renew the address
type refusal struct{ code, since atomic.Int64 }

func (r *refusal) note(err error) {
	if c := httpCode(err); c == 401 || c == 403 {
		if r.code.Swap(int64(c)) == 0 {
			r.since.Store(time.Now().Unix())
		}
	}
}

func (r *refusal) clear() {
	if r.code.Load() != 0 {
		r.code.Store(0)
	}
}

func (r *refusal) stat() map[string]int64 {
	if c := r.code.Load(); c != 0 {
		return map[string]int64{"code": c, "since": r.since.Load()}
	}
	return nil
}

func newStatusErr(resp *http.Response) error {
	e := &statusErr{code: resp.StatusCode}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
		e.wait = time.Duration(s) * time.Second
	}
	return e
}

func httpCode(err error) int {
	var se *statusErr
	if errors.As(err, &se) {
		return se.code
	}
	return 0
}

// hardErr: the source clearly refuses or does not exist (401, 403, 404, 410, connection refused, unknown domain, missing ClearKey)
func hardErr(err error) bool {
	if errors.Is(err, errNoKey) || errors.Is(err, errNpStatus) || errors.Is(err, errEmpty) {
		return true // no ClearKey for this content / a NexPanel source showing its status clip: asking again does not help
	}
	switch httpCode(err) {
	case 401, 403, 404, 410:
		return true
	}
	var de *net.DNSError
	if errors.As(err, &de) && de.IsNotFound {
		return true
	}
	// the source's own refusal; the channel's proxy refusing is a failing proxy (pathhealth.go), worth another try
	return !proxyDown(err) && (errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH))
}

// transient: worth asking again (timeout, reset, overloaded or rate-limited source), not a refused or missing file
func transient(err error) bool {
	if errors.Is(err, errAbandon) {
		return false
	}
	c := httpCode(err)
	return !hardErr(err) && (c == 0 || c == 408 || c == 425 || c == 429 || c >= 500)
}

func backoff(try int, err error) time.Duration {
	var se *statusErr
	if errors.As(err, &se) && se.wait > 0 {
		return min(se.wait, 10*time.Second)
	}
	return time.Duration(500<<try) * time.Millisecond
}

// backoffJitter: backoff with Shaka's fuzz (x 0.5 to 1.5) so the channels sharing a proxy do not all ask again at the same
// moment; the source's Retry-After is never shortened (up to + 20 %)
func backoffJitter(try int, err error) time.Duration {
	b := backoff(try, err)
	if se := (*statusErr)(nil); errors.As(err, &se) && se.wait > 0 {
		return b + time.Duration(rand.Int64N(int64(b)/5+1))
	}
	return b/2 + time.Duration(rand.Int64N(int64(b)+1))
}

// getRetry asks a playlist / segment / key again on transient failures (0.5 s, 1 s, 2 s, or the source's Retry-After)
// so a hiccup at the provider never cuts the channel
func getRetry(ctx context.Context, get func(string) ([]byte, string, error), u string) ([]byte, string, error) {
	var err error
	for try := 0; ; try++ {
		var b []byte
		var final string
		if b, final, err = get(u); err == nil || !transient(err) || ctx.Err() != nil || try == 2 {
			return b, final, err
		}
		sleepCtx(ctx, backoffJitter(try, err))
	}
}
