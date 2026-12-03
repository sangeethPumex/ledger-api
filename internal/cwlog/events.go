package cwlog

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"runtime/metrics"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxBody = 32 << 10 // bytes of each request and response body that are logged

// Credentials never go to the logs: these headers, and these JSON fields (push subscriptions included).
var (
	secretHeaders = map[string]bool{"X-Api-Key": true, "Authorization": true, "Proxy-Authorization": true, "Cookie": true, "Set-Cookie": true}
	secretFields  = regexp.MustCompile(`(?i)"(auth|p256dh|endpoint|secret|password|token|api_?key)"\s*:\s*"(?:[^"\\]|\\.)*"?`)
)

// capped keeps the first maxBody bytes written to it and counts the rest.
type capped struct {
	buf bytes.Buffer
	n   int
}

func (c *capped) Write(p []byte) (int, error) {
	c.n += len(p)
	c.buf.Write(p[:min(len(p), maxBody-c.buf.Len())])
	return len(p), nil
}

// text is the body as logged: only JSON, text and untyped bodies, with credentials blanked.
func (c *capped) text(contentType string) string {
	if c.n == 0 {
		return ""
	}
	if contentType != "" && !strings.Contains(contentType, "json") && !strings.HasPrefix(contentType, "text/") {
		return "[" + contentType + " not logged]"
	}
	return secretFields.ReplaceAllString(c.buf.String(), `"$1":"[redacted]"`)
}

type recorder struct {
	http.ResponseWriter
	status int
	user   string
	body   capped
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

type teeBody struct {
	io.Reader
	io.Closer
}

// Requests logs every request with its reply. A request body is captured as far as the handler reads it.
func Requests(next http.Handler) http.Handler {
	if sink == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w}
		in := &capped{}
		headers := map[string]string{}
		for k, v := range r.Header {
			if secretHeaders[k] {
				headers[k] = "[redacted]"
			} else {
				headers[k] = strings.Join(v, ", ")
			}
		}
		method, path, query := r.Method, r.URL.Path, r.URL.RawQuery
		r.Body = teeBody{io.TeeReader(r.Body, in), r.Body}
		returned := false
		// Deferred so that a panicking handler is logged too; the panic carries on to net/http.
		defer func() {
			status := rec.status
			if status == 0 && returned {
				status = http.StatusOK
			} else if status == 0 {
				status = http.StatusInternalServerError
			}
			emit("request", rec.user, map[string]any{
				"method": method, "path": path, "query": query, "status": status, "panic": !returned,
				"duration_ms": ms(time.Since(start)), "remote_addr": r.RemoteAddr, "host": r.Host, "proto": r.Proto, "headers": headers,
				"request_bytes": in.n, "request_body": in.text(r.Header.Get("Content-Type")),
				"response_bytes": rec.body.n, "response_body": rec.body.text(rec.Header().Get("Content-Type")),
			})
		}()
		next.ServeHTTP(rec, r)
		returned = true
	})
}

// Tag names the person on the request event and on everything done with the request's context.
// It goes directly inside Requests.
func Tag(user string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rec, ok := w.(*recorder); ok {
			rec.user = user
		}
		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), user)))
	})
}

// outbound logs calls to other services (LLM, market data, push). Only the host: paths and queries can carry keys.
type outbound struct{ next http.RoundTripper }

func (o outbound) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := o.next.RoundTrip(r)
	f := map[string]any{"method": r.Method, "host": r.URL.Host, "duration_ms": ms(time.Since(start))} // time to the response headers
	if res != nil {
		f["status"] = res.StatusCode
	}
	if err != nil {
		f["error"] = err.Error()
	}
	emit("outbound", userOf(r.Context()), f)
	return res, err
}

// Postgres times database calls, without their SQL arguments or rows. It is nil (no tracing) when logging is off.
func Postgres() pgx.QueryTracer {
	if sink == nil {
		return nil
	}
	return tracer{}
}

type tracer struct{}

type traceKey struct{}

type traced struct {
	start   time.Time
	command string
}

func begin(ctx context.Context, command string) context.Context {
	return context.WithValue(ctx, traceKey{}, traced{time.Now(), command})
}

func end(ctx context.Context, err error) {
	t, ok := ctx.Value(traceKey{}).(traced)
	if !ok {
		return
	}
	f := map[string]any{"command": t.command, "duration_ms": ms(time.Since(t.start))}
	if err != nil {
		f["error"] = err.Error()
	}
	emit("postgres", userOf(ctx), f)
}

// head is the start of a statement, enough to tell queries apart. Values travel as arguments, never in the text.
func head(sql string) string {
	s := strings.Join(strings.Fields(sql), " ")
	return s[:min(len(s), 160)]
}

func (tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return begin(ctx, head(d.SQL))
}

func (tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	end(ctx, d.Err)
}

func (tracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchStartData) context.Context {
	command := "batch"
	if q := d.Batch.QueuedQueries; len(q) > 0 {
		command = fmt.Sprintf("batch of %d: %s", len(q), head(q[0].SQL))
	}
	return begin(ctx, command)
}

func (tracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (tracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchEndData) {
	end(ctx, d.Err)
}

// Job times one run of a background job; call the returned func with the run's error, or nil.
func Job(ctx context.Context, name string) func(error) {
	start := time.Now()
	return func(err error) {
		f := map[string]any{"job": name, "duration_ms": ms(time.Since(start))}
		if err != nil {
			f["error"] = err.Error()
		}
		emit("worker", userOf(ctx), f)
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func sampleRuntime(every time.Duration) {
	for {
		emit("runtime", "", map[string]any{"metrics": runtimeMetrics()})
		time.Sleep(every)
	}
}

// runtimeMetrics is everything the Go runtime reports: heap and other memory, goroutines, threads, GC and scheduler.
// Histograms (GC pauses, scheduling latency) are summed up as count, p50, p99 and max since the process started.
func runtimeMetrics() map[string]any {
	var samples []metrics.Sample
	for _, d := range metrics.All() {
		if !strings.HasPrefix(d.Name, "/godebug/") {
			samples = append(samples, metrics.Sample{Name: d.Name})
		}
	}
	metrics.Read(samples)
	out := map[string]any{}
	for _, s := range samples {
		switch s.Value.Kind() {
		case metrics.KindUint64:
			out[s.Name] = s.Value.Uint64()
		case metrics.KindFloat64:
			if v := s.Value.Float64(); !math.IsNaN(v) && !math.IsInf(v, 0) {
				out[s.Name] = v
			}
		case metrics.KindFloat64Histogram:
			out[s.Name] = summary(s.Value.Float64Histogram())
		}
	}
	return out
}

// summary reports each quantile as the upper edge of its bucket (the lower edge for the open-ended last one).
func summary(h *metrics.Float64Histogram) map[string]any {
	var total uint64
	for _, c := range h.Counts {
		total += c
	}
	at := func(q float64) float64 {
		var seen uint64
		for i, c := range h.Counts {
			seen += c
			if c > 0 && float64(seen) >= q*float64(total) {
				if v := h.Buckets[i+1]; !math.IsInf(v, 1) {
					return v
				}
				return h.Buckets[i]
			}
		}
		return 0
	}
	return map[string]any{"count": total, "p50": at(0.5), "p99": at(0.99), "max": at(1)}
}
