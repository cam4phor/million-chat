package graph

import (
	"context"
	"errors"
	"fmt"
	"github.com/million-chat/mc/internal/store"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

func okHandler(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte(`{"recipient_id":"U1","message_id":"mid.1"}`))
}

func checkPost(t *testing.T, r *rec, wantPath, wantBody string) {
	t.Helper()
	if r.method != "POST" || r.path != wantPath {
		t.Fatalf("request = %s %s, want POST %s", r.method, r.path, wantPath)
	}
	if r.auth != "Bearer "+testToken {
		t.Fatalf("auth = %q", r.auth)
	}
	if r.ctype != "application/json" {
		t.Fatalf("content-type = %q", r.ctype)
	}
	if strings.Contains(r.rawURL, testToken) {
		t.Fatalf("token in URL: %s", r.rawURL)
	}
	if r.body != wantBody {
		t.Fatalf("body = %s\nwant   %s", r.body, wantBody)
	}
}

func TestPrivateReply_Shape(t *testing.T) {
	srv, r := newServer(t, okHandler)
	c := newClient(srv, NopObserver{}, 0)
	res, err := c.PrivateReply(context.Background(), 1, "C1", meta.Message{
		Text:    "hi",
		Buttons: []meta.Button{{Title: "Send it", Payload: "r:7:greeting"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.MessageID != "mid.1" {
		t.Fatalf("MessageID = %q", res.MessageID)
	}
	checkPost(t, r, "/v27.0/"+testIGID+"/messages",
		`{"recipient":{"comment_id":"C1"},"message":{"attachment":{"type":"template","payload":{"template_type":"button","text":"hi","buttons":[{"type":"postback","title":"Send it","payload":"r:7:greeting"}]}}}}`)
}

func TestSendDM_TextOnly(t *testing.T) {
	srv, r := newServer(t, okHandler)
	c := newClient(srv, NopObserver{}, 0)
	if _, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	checkPost(t, r, "/v27.0/"+testIGID+"/messages", `{"recipient":{"id":"U1"},"message":{"text":"hello"}}`)
}

func TestSendDM_Buttons(t *testing.T) {
	srv, r := newServer(t, okHandler)
	c := newClient(srv, NopObserver{}, 0)
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "t", Buttons: []meta.Button{{Title: "B", Payload: "p"}}})
	if err != nil {
		t.Fatal(err)
	}
	checkPost(t, r, "/v27.0/"+testIGID+"/messages",
		`{"recipient":{"id":"U1"},"message":{"attachment":{"type":"template","payload":{"template_type":"button","text":"t","buttons":[{"type":"postback","title":"B","payload":"p"}]}}}}`)
}

func TestSendDM_Cards(t *testing.T) {
	srv, r := newServer(t, okHandler)
	c := newClient(srv, NopObserver{}, 0)
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Cards: []meta.Card{
		{Title: "T", Subtitle: "S", ImageURL: "https://img.test/a.jpg", Buttons: []meta.Button{{Title: "Pick", Payload: "pick:1"}}},
		{Title: "T2"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	checkPost(t, r, "/v27.0/"+testIGID+"/messages",
		`{"recipient":{"id":"U1"},"message":{"attachment":{"type":"template","payload":{"template_type":"generic","elements":[{"title":"T","subtitle":"S","image_url":"https://img.test/a.jpg","buttons":[{"type":"postback","title":"Pick","payload":"pick:1"}]},{"title":"T2"}]}}}}`)
}

func TestPublicReply(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"id":"R1"}`)) })
	c := newClient(srv, NopObserver{}, 0)
	res, err := c.PublicReply(context.Background(), 1, "C1", "thanks")
	if err != nil {
		t.Fatal(err)
	}
	checkPost(t, r, "/v27.0/C1/replies", `{"message":"thanks"}`)
	if res.MessageID != "R1" {
		t.Fatalf("MessageID = %q, want the reply id R1", res.MessageID)
	}
}

func TestSuccess_NoMessageID(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`not json`)) })
	c := newClient(srv, NopObserver{}, 0)
	res, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	if err != nil || res.MessageID != "" {
		t.Fatalf("res=%+v err=%v, want empty success", res, err)
	}
}

func TestErrors_GraphBody(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"code":4,"error_subcode":2446079,"message":"x"}}`))
	})
	c := newClient(srv, NopObserver{}, 0)
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	var ge *meta.GraphError
	if !errors.As(err, &ge) || *ge != (meta.GraphError{HTTPStatus: 400, Code: 4, Subcode: 2446079, Message: "x"}) {
		t.Fatalf("err = %#v", err)
	}
}

func TestErrors_NonJSON(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"html502", 502, "<html>Bad Gateway</html>"},
		{"empty500", 500, ""},
		{"truncated503", 503, `{"error":{"code":1,"mess`},
		{"html404", 404, "<html>nope</html>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body))
			})
			c := newClient(srv, NopObserver{}, 0)
			_, err := c.PublicReply(context.Background(), 1, "C1", "x")
			var ge *meta.GraphError
			if !errors.As(err, &ge) || *ge != (meta.GraphError{HTTPStatus: tc.status}) {
				t.Fatalf("err = %#v", err)
			}
		})
	}
}

func TestTimeout(t *testing.T) {
	release := make(chan struct{})
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	defer close(release)
	c := newClient(srv, NopObserver{}, 50*time.Millisecond)
	start := time.Now()
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	var ge *meta.GraphError
	if !errors.As(err, &ge) || *ge != (meta.GraphError{}) {
		t.Fatalf("err = %#v, want empty GraphError", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
}

func TestTransportError(t *testing.T) {
	srv, _ := newServer(t, okHandler)
	c := newClient(srv, NopObserver{}, 0)
	srv.Close() // connection refused
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	var ge *meta.GraphError
	if !errors.As(err, &ge) || *ge != (meta.GraphError{}) {
		t.Fatalf("err = %#v", err)
	}
}

func TestUsageHeader(t *testing.T) {
	cases := []struct {
		name, hdr string
		want      float64
	}{
		{"max", `{"call_count":85,"total_cputime":10,"total_time":40}`, 85},
		{"cpu", `{"call_count":1,"total_cputime":90.5,"total_time":40}`, 90.5},
		{"absent", ``, -1},
		{"malformed", `{call_count`, -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.hdr != "" {
					w.Header().Set("X-App-Usage", tc.hdr)
				}
				w.Write([]byte(`{"message_id":"m"}`))
			})
			obs := &obsRec{}
			c := newClient(srv, obs, 0)
			if _, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"}); err != nil {
				t.Fatal(err)
			}
			if len(obs.calls) != 1 || obs.calls[0] != (obsCall{"send_dm", 200, 0, tc.want}) {
				t.Fatalf("observer = %+v", obs.calls)
			}
		})
	}
}

// Review item 7: first DMs and public replies report their usage in
// X-Business-Use-Case-Usage, not X-App-Usage. The larger figure counts.
func TestBusinessUseCaseUsageHeader(t *testing.T) {
	cases := []struct {
		name, app, buc string
		want           float64
	}{
		{"buc only", ``, `{"1550":[{"type":"messenger","call_count":12,"total_cputime":3,"total_time":70,"estimated_time_to_regain_access":0}]}`, 70},
		{"buc larger", `{"call_count":5}`, `{"17841":[{"type":"instagram","call_count":40}],"99":[{"type":"pages","call_count":91}]}`, 91},
		{"app larger", `{"call_count":60}`, `{"17841":[{"type":"instagram","call_count":20}]}`, 60},
		{"buc malformed", `{"call_count":5}`, `{oops`, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.app != "" {
					w.Header().Set("X-App-Usage", tc.app)
				}
				w.Header().Set("X-Business-Use-Case-Usage", tc.buc)
				w.Write([]byte(`{"message_id":"m"}`))
			})
			obs := &obsRec{}
			c := newClient(srv, obs, 0)
			if _, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"}); err != nil {
				t.Fatal(err)
			}
			if len(obs.calls) != 1 || obs.calls[0].pct != tc.want {
				t.Fatalf("observer = %+v, want usage %v", obs.calls, tc.want)
			}
		})
	}
}

func TestObserver_ErrorReportsCode(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-App-Usage", `{"call_count":99}`)
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"code":613,"message":"m"}}`))
	})
	obs := &obsRec{}
	c := newClient(srv, obs, 0)
	c.PrivateReply(context.Background(), 1, "C1", meta.Message{Text: "x"})
	if len(obs.calls) != 1 || obs.calls[0] != (obsCall{"private_reply", 400, 613, 99}) {
		t.Fatalf("observer = %+v", obs.calls)
	}
}

func TestTokenNeverInError(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		// An echoed body with the token inside, as a hostile or buggy proxy might.
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"code":190,"message":"bad ` + testToken + `"}}`))
	})
	c := newClient(srv, NopObserver{}, 0)
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	var ge *meta.GraphError
	if !errors.As(err, &ge) || strings.Contains(ge.Message, testToken) || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v", err)
	}
	srv2, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(502)
		w.Write([]byte(testToken))
	})
	_, err = newClient(srv2, NopObserver{}, 0).SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v", err)
	}
	srv2.Close()
	_, err = newClient(srv2, NopObserver{}, 0).SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("transport err = %v", err)
	}
}

func TestTokenSourceError(t *testing.T) {
	srv, r := newServer(t, okHandler)
	c := New(Config{GraphBase: srv.URL, Version: "v27.0", HTTP: srv.Client()}, failSrc{}, NopObserver{})
	_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	if err == nil || r.calls != 0 {
		t.Fatalf("err=%v calls=%d: want error and no HTTP call", err, r.calls)
	}
}

type failSrc struct{}

func (failSrc) Token(context.Context, int64) (Cred, error) {
	return Cred{}, errors.New("no token")
}

func TestErrors_CutOffBody(t *testing.T) {
	for _, status := range []int{503, 400} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "500")
				w.WriteHeader(status)
				w.Write([]byte(`{"error":`))
				w.(http.Flusher).Flush()
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
			})
			c := newClient(srv, NopObserver{}, 0)
			_, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
			var ge *meta.GraphError
			if !errors.As(err, &ge) || *ge != (meta.GraphError{HTTPStatus: status}) {
				t.Fatalf("err = %#v", err)
			}
		})
	}
}

type failTok struct{ err error }

func (f failTok) Token(context.Context, int64) (Cred, error) { return Cred{}, f.err }

// A token that cannot be loaded means no request left: the error says so, so
// Classify never calls the send delivery-uncertain.
func TestTokenLoadFailure_IsNotSent(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		retryable bool
	}{
		{"no token", store.ErrNoToken, false},
		{"unreadable", fmt.Errorf("account 1: %w", store.ErrTokenUnreadable), false},
		{"db error", errors.New("load account 1: connection refused"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, r := newServer(t, okHandler)
			cl := newClient(srv, nil, 0)
			cl.ts = failTok{c.err}
			_, err := cl.SendDM(t.Context(), 1, "U1", meta.Message{Text: "hi"})
			var ns *meta.NotSentError
			if !errors.As(err, &ns) || ns.Retryable != c.retryable || !errors.Is(err, c.err) {
				t.Fatalf("err = %v (%T), want NotSentError retryable=%v wrapping %v", err, err, c.retryable, c.err)
			}
			if r.calls != 0 {
				t.Fatalf("requests = %d, want 0", r.calls)
			}
		})
	}
}
