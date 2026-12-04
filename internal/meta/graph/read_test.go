package graph

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

var (
	_ meta.Meta     = (*Client)(nil)
	_ meta.Accounts = (*Client)(nil)
)

func TestFollowCheck(t *testing.T) {
	for _, want := range []bool{true, false} {
		srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"is_user_follow_business":%t,"id":"555"}`, want)
		})
		got, err := newClient(srv, nil, 0).FollowCheck(t.Context(), 1, "555")
		if err != nil || got != want {
			t.Fatalf("FollowCheck = %v, %v; want %v", got, err, want)
		}
		if r.method != "GET" || r.path != "/v27.0/555" || r.auth != "Bearer "+testToken {
			t.Errorf("request = %s %s auth %q", r.method, r.path, r.auth)
		}
		if q := mustQuery(t, r.rawURL); q.Get("fields") != "is_user_follow_business" {
			t.Errorf("fields = %q", q.Get("fields"))
		}
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestRecentOutgoing(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"id":"c1","messages":{"data":[
			{"message":"new from me","from":{"id":%q},"created_time":"2026-12-04T10:00:00+0000"},
			{"message":"new from them","from":{"id":"555"},"created_time":"2026-12-04T10:01:00+0000"},
			{"message":"old from me","from":{"id":%q},"created_time":"2026-12-04T08:00:00+0000"}]}}]}`, testIGID, testIGID)
	})
	since := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	got, err := newClient(srv, nil, 0).RecentOutgoing(t.Context(), 1, "555", since)
	if err != nil || !reflect.DeepEqual(got, []string{"new from me"}) {
		t.Fatalf("RecentOutgoing = %v, %v", got, err)
	}
	q := mustQuery(t, r.rawURL)
	if r.path != "/v27.0/"+testIGID+"/conversations" || q.Get("platform") != "instagram" || q.Get("user_id") != "555" ||
		q.Get("fields") != "messages.limit(10){message,from,created_time}" {
		t.Errorf("request = %s", r.rawURL)
	}
}

func TestListComments_PagesAndStops(t *testing.T) {
	var srv *httpServer
	pages := 0
	s, r := newServer(t, func(w http.ResponseWriter, req *http.Request) {
		pages++
		if req.URL.Query().Get("page") == "2" {
			// the old comment ends the walk; page 3 must never be asked for
			fmt.Fprintf(w, `{"data":[{"id":"c3","text":"three","timestamp":"2026-12-04T09:30:00+0000","from":{"id":"u3"}},
				{"id":"c4","text":"old","timestamp":"2026-12-04T07:00:00+0000","from":{"id":"u4"}}],
				"paging":{"next":"%s/v27.0/m1/comments?page=3"}}`, srv.URL)
			return
		}
		fmt.Fprintf(w, `{"data":[{"id":"c1","text":"one","timestamp":"2026-12-04T10:00:00+0000","from":{"id":"u1"}},
			{"id":"c2","text":"two","timestamp":"2026-12-04T09:45:00+0000","from":{"id":"u2"}}],
			"paging":{"next":"%s/v27.0/m1/comments?page=2"}}`, srv.URL)
	})
	srv = &httpServer{URL: s.URL}
	since := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	got, err := newClient(s, nil, 0).ListComments(t.Context(), 1, "m1", since)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
	}
	if !reflect.DeepEqual(ids, []string{"c1", "c2", "c3"}) || pages != 2 {
		t.Fatalf("ids = %v after %d pages", ids, pages)
	}
	if got[0].FromID != "u1" || got[0].Text != "one" || got[0].MediaID != "m1" ||
		!got[0].CommentedAt.Equal(time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("comment = %+v", got[0])
	}
	if q := mustQuery(t, r.rawURL); r.path != "/v27.0/m1/comments" || q.Get("page") != "2" {
		t.Errorf("last request = %s", r.rawURL)
	}
}

type httpServer struct{ URL string }

func TestListComments_FirstRequestFields(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"data":[]}`) })
	if _, err := newClient(srv, nil, 0).ListComments(t.Context(), 1, "m1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if q := mustQuery(t, r.rawURL); q.Get("fields") != "id,text,timestamp,from" {
		t.Errorf("fields = %q", q.Get("fields"))
	}
}

// A paging.next that points at another host is never followed: the bearer
// token must not leave GraphBase.
func TestListComments_ForeignNextRefused(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[],"paging":{"next":"http://127.0.0.1:1/evil"}}`)
	})
	_, err := newClient(srv, nil, 0).ListComments(t.Context(), 1, "m1", time.Time{})
	if err == nil || r.calls != 1 {
		t.Fatalf("err = %v, calls = %d; want an error after one call", err, r.calls)
	}
}

func TestListComments_PageCap(t *testing.T) {
	var base string
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"id":"c","text":"x","timestamp":"2026-12-04T10:00:00+0000","from":{"id":"u"}}],"paging":{"next":"%s/v27.0/m1/comments?x=1"}}`, base)
	})
	base = srv.URL
	got, err := newClient(srv, nil, 0).ListComments(t.Context(), 1, "m1", time.Time{})
	if err != nil || r.calls != maxCommentPages || len(got) != maxCommentPages {
		t.Fatalf("calls = %d, comments = %d, err = %v; want %d pages", r.calls, len(got), err, maxCommentPages)
	}
}

func TestSubscribe(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"success":true}`) })
	if err := newClient(srv, nil, 0).Subscribe(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	q := mustQuery(t, r.rawURL)
	if r.method != "POST" || r.path != "/v27.0/"+testIGID+"/subscribed_apps" ||
		q.Get("subscribed_fields") != "comments,messages,messaging_postbacks" {
		t.Errorf("request = %s %s", r.method, r.rawURL)
	}
}

func TestSubscribedApps(t *testing.T) {
	for body, want := range map[string]bool{
		`{"data":[{"id":"app","subscribed_fields":["comments"]}]}`: true,
		`{"data":[]}`: false,
	} {
		srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
		got, err := newClient(srv, nil, 0).SubscribedApps(t.Context(), 1)
		if err != nil || got != want {
			t.Errorf("%s: got %v, %v; want %v", body, got, err, want)
		}
		if r.method != "GET" || r.path != "/v27.0/"+testIGID+"/subscribed_apps" {
			t.Errorf("request = %s %s", r.method, r.path)
		}
	}
}

func TestReadError_IsGraphError(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"error":{"code":190,"message":"bad %s"}}`, testToken)
	})
	_, err := newClient(srv, nil, 0).FollowCheck(t.Context(), 1, "555")
	ge, ok := err.(*meta.GraphError)
	if !ok || ge.Code != 190 || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v (%T)", err, err)
	}
}

func TestMe(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"user_id":"17841","username":"shop","profile_picture_url":"https://x/p.jpg"}`)
	})
	got, err := newClient(srv, nil, 0).Me(t.Context(), "TOK-other")
	want := meta.Profile{IGUserID: "17841", Username: "shop", PictureURL: "https://x/p.jpg"}
	if err != nil || got != want {
		t.Fatalf("Me = %+v, %v", got, err)
	}
	if r.method != "GET" || r.path != "/v27.0/me" || r.auth != "Bearer TOK-other" ||
		mustQuery(t, r.rawURL).Get("fields") != "user_id,username,profile_picture_url" {
		t.Errorf("request = %s %s auth %q", r.method, r.rawURL, r.auth)
	}
}

func TestListReels(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[
			{"id":"r1","caption":"cap","media_type":"VIDEO","media_product_type":"REELS","thumbnail_url":"https://x/t.jpg","permalink":"https://x/r1","timestamp":"2026-12-04T10:00:00+0000"},
			{"id":"p1","media_type":"IMAGE","media_product_type":"FEED","timestamp":"2026-12-04T11:00:00+0000"}],
			"paging":{"cursors":{"after":"CUR2"},"next":"https://x/next"}}`)
	})
	reels, next, err := newClient(srv, nil, 0).ListReels(t.Context(), 1, "CUR1")
	if err != nil || next != "CUR2" || len(reels) != 1 {
		t.Fatalf("reels = %+v next %q err %v", reels, next, err)
	}
	want := meta.Reel{ID: "r1", Caption: "cap", MediaType: "VIDEO", ThumbnailURL: "https://x/t.jpg", Permalink: "https://x/r1",
		Timestamp: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	if !reflect.DeepEqual(reels[0], want) {
		t.Errorf("reel = %+v", reels[0])
	}
	q := mustQuery(t, r.rawURL)
	if r.path != "/v27.0/"+testIGID+"/media" || q.Get("after") != "CUR1" ||
		q.Get("fields") != "id,caption,media_type,media_product_type,thumbnail_url,permalink,timestamp" {
		t.Errorf("request = %s", r.rawURL)
	}
}

func TestListReels_LastPage(t *testing.T) {
	srv, r := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[],"paging":{"cursors":{"after":"CUR9"}}}`)
	})
	_, next, err := newClient(srv, nil, 0).ListReels(t.Context(), 1, "")
	if err != nil || next != "" || mustQuery(t, r.rawURL).Has("after") {
		t.Fatalf("next = %q err %v url %s", next, err, r.rawURL)
	}
}

// An unreadable timestamp is an unknown result, never a stop signal or a drop.
func TestListComments_BadTimestampIsError(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"c1","text":"x","timestamp":"garbage","from":{"id":"u"}}]}`)
	})
	_, err := newClient(srv, nil, 0).ListComments(t.Context(), 1, "m1", time.Time{})
	if ge, ok := err.(*meta.GraphError); !ok || ge.Code != 0 || ge.HTTPStatus != 0 {
		t.Fatalf("err = %v, want the empty GraphError", err)
	}
}

func TestRecentOutgoing_BadTimestampIsError(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"messages":{"data":[{"message":"hi","from":{"id":%q},"created_time":""}]}}]}`, testIGID)
	})
	got, err := newClient(srv, nil, 0).RecentOutgoing(t.Context(), 1, "555", time.Time{})
	if ge, ok := err.(*meta.GraphError); !ok || ge.Code != 0 || got != nil {
		t.Fatalf("got %v, err = %v, want the empty GraphError", got, err)
	}
}

func TestRecentOutgoing_SkipsEmptyText(t *testing.T) {
	srv, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"messages":{"data":[{"from":{"id":%q},"created_time":"2026-12-04T10:00:00+0000"},
			{"message":"hi","from":{"id":%q},"created_time":"2026-12-04T10:00:00+0000"}]}}]}`, testIGID, testIGID)
	})
	got, err := newClient(srv, nil, 0).RecentOutgoing(t.Context(), 1, "555", time.Time{})
	if err != nil || !reflect.DeepEqual(got, []string{"hi"}) {
		t.Fatalf("got %v, %v", got, err)
	}
}
