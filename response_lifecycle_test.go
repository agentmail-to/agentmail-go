package agentmail_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	am "github.com/agentmail-to/agentmail-go"
	"github.com/agentmail-to/agentmail-go/option"
)

func TestZoneFileReleasesConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/domains/example.org/zone-file":
			io.WriteString(w, "zone data")
		case "/v0/inboxes":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"count":0,"inboxes":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tr := &http.Transport{MaxConnsPerHost: 1}
	defer tr.CloseIdleConnections()
	client := am.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithHTTPClient(&http.Client{Transport: tr}), option.WithMaxRetries(0))
	// Keep the first context live so its cancellation cannot free the slot.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := client.Domains.GetZoneFile(ctx, "example.org"); err != nil {
		t.Fatal(err)
	}
	check, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if _, err := client.Inboxes.List(check, am.InboxListParams{}); err != nil {
		t.Fatalf("subsequent inbox request: %v", err)
	}
}

type trackedResponse struct {
	*strings.Reader
	closes int
	ctx    context.Context
	cancel context.CancelFunc
}

func (b *trackedResponse) Close() error { b.closes++; return nil }
func (b *trackedResponse) Do(req *http.Request) (*http.Response, error) {
	b.ctx = req.Context()
	if b.cancel != nil {
		b.cancel()
	}
	return &http.Response{Request: req, StatusCode: 200, Header: http.Header{"Content-Type": {"text/plain"}}, Body: b}, nil
}

func TestResponseOwnership(t *testing.T) {
	const data = "zone data"
	for _, mode := range []string{"discard", "cancel", "bytes", "response option", "body option", "direct response"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			body := &trackedResponse{Reader: strings.NewReader(data)}
			client := am.NewClient(option.WithAPIKey("test"), option.WithHTTPClient(body), option.WithRequestTimeout(time.Minute))
			var raw *http.Response
			var dst []byte
			var opts []option.RequestOption
			switch mode {
			case "cancel":
				body.cancel = cancel
			case "bytes":
				opts = append(opts, option.WithResponseBodyInto(&dst))
			case "response option":
				opts = append(opts, option.WithResponseInto(&raw))
			case "body option":
				opts = append(opts, option.WithResponseBodyInto(&raw))
			}
			var err error
			if mode == "direct response" {
				err = client.Get(ctx, "v0/test", nil, &raw)
			} else {
				err = client.Domains.GetZoneFile(ctx, "example.org", opts...)
			}
			if mode == "cancel" {
				if err != context.Canceled {
					t.Fatalf("expected cancellation, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "discard", "cancel":
				if body.Len() != len(data) {
					t.Error("unexpected read of unclaimed body")
				}
			case "bytes":
				if string(dst) != data {
					t.Errorf("decoded %q", dst)
				}
			default:
				if raw == nil || body.closes != 0 || body.ctx.Err() != nil {
					t.Fatal("raw response unavailable or closed early")
				}
				got, err := io.ReadAll(raw.Body)
				if err != nil || string(got) != data {
					t.Errorf("raw read: %q, %v", got, err)
				}
				if err := raw.Body.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if body.closes != 1 {
				t.Errorf("Close called %d times, want 1", body.closes)
			}
			if body.ctx.Err() != context.Canceled {
				t.Error("attempt context still active")
			}
		})
	}
}
