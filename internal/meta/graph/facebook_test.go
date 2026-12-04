package graph

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/million-chat/mc/internal/meta"
	"github.com/million-chat/mc/internal/store"
)

// fbSrc is a Facebook Login account: the Page token for every call.
type fbSrc struct{ noPage bool }

func (fbSrc) Token(context.Context, int64) (Cred, error) {
	return Cred{IGUserID: testIGID, Token: testPageToken, Facebook: true, PageID: testPageID}, nil
}

func (s fbSrc) PageToken(context.Context, int64) (string, string, error) {
	if s.noPage {
		return "", "", store.ErrNoPageToken
	}
	return testPageID, testPageToken, nil
}

func (fbSrc) DropPageToken(context.Context, int64) error { return nil }

// fbServer serves both hosts: Instagram Login under /ig, Facebook under /fb.
func fbServer(t *testing.T, src TokenSource, h func(w http.ResponseWriter, r *http.Request)) (*Client, *[]hit) {
	t.Helper()
	var mu sync.Mutex
	hits := &[]hit{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*hits = append(*hits, hit{path: r.URL.Path + "?" + r.URL.RawQuery, auth: r.Header.Get("Authorization")})
		mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return New(Config{GraphBase: srv.URL + "/ig", FBGraphBase: srv.URL + "/fb", Version: "v27.0", AppID: "APP1",
		HTTP: srv.Client(), CallTimeout: 2 * time.Second}, src, nil), hits
}

func TestFacebook_CallsGoToFacebookHostWithPageToken(t *testing.T) {
	c, hits := fbServer(t, fbSrc{}, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[],"message_id":"m","id":"x","is_user_follow_business":true,"success":true}`))
	})
	ctx := context.Background()
	if _, err := c.SendDM(ctx, 1, "U1", meta.Message{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.ListReels(ctx, 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RecentOutgoing(ctx, 1, "U1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := c.Subscribe(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.FollowCheck(ctx, 1, "U1"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/fb/v27.0/" + testPageID + "/messages?",
		"/fb/v27.0/" + testIGID + "/media?",
		"/fb/v27.0/" + testPageID + "/conversations?",
		"/fb/v27.0/" + testPageID + "/subscribed_apps?subscribed_fields=feed",
		"/fb/v27.0/U1?",
	}
	if len(*hits) != len(want) {
		t.Fatalf("hits = %+v", *hits)
	}
	for i, h := range *hits {
		if len(h.path) < len(want[i]) || h.path[:len(want[i])] != want[i] {
			t.Errorf("call %d = %s, want prefix %s", i, h.path, want[i])
		}
		if h.auth != "Bearer "+testPageToken {
			t.Errorf("call %d auth = %q", i, h.auth)
		}
	}
}

func TestFacebook_FallbackSendIsOnFacebookHost(t *testing.T) {
	c, hits := fbServer(t, fbSrc{}, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fb/v27.0/"+testPageID+"/messages" {
			graphErr(w, 400, `{"error":{"code":230,"message":"refused"}}`)
			return
		}
		w.Write([]byte(`{"message_id":"m2"}`))
	})
	res, err := c.SendDM(context.Background(), 1, "U1", meta.Message{Text: "x"})
	if err != nil || res.MessageID != "m2" {
		t.Fatalf("SendDM = %+v, %v", res, err)
	}
	if len(*hits) != 2 || (*hits)[1].path != "/fb/v27.0/"+testIGID+"/messages?" {
		t.Fatalf("hits = %+v", *hits)
	}
}

func TestFacebook_SubscribedAppsLooksForThisApp(t *testing.T) {
	for body, want := range map[string]bool{
		`{"data":[{"id":"OTHER","name":"ins_automation"}]}`:             false,
		`{"data":[{"id":"OTHER"},{"id":"APP1","name":"million_chat"}]}`: true,
		`{"data":[]}`: false,
	} {
		c, hits := fbServer(t, fbSrc{}, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) })
		got, err := c.SubscribedApps(context.Background(), 1)
		if err != nil || got != want {
			t.Errorf("%s: SubscribedApps = %v, %v; want %v", body, got, err, want)
		}
		if (*hits)[0].path != "/fb/v27.0/"+testPageID+"/subscribed_apps?" {
			t.Errorf("path = %s", (*hits)[0].path)
		}
	}
}

func TestFacebook_NextPageMustStayOnFacebookHost(t *testing.T) {
	c, _ := fbServer(t, fbSrc{}, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"data":[]}`)) })
	srvURL := c.cfg.FBGraphBase[:len(c.cfg.FBGraphBase)-len("/fb")]
	// Same scheme and host: allowed. A different host is refused.
	if _, err := c.getNext(context.Background(), "k", 1, "https://evil.test/x"); err != errForeignNext {
		t.Fatalf("foreign host err = %v", err)
	}
	if _, err := c.getNext(context.Background(), "k", 1, srvURL+"/fb/v27.0/next"); err != nil {
		t.Fatalf("own host err = %v", err)
	}
}

func TestFacebook_PermissionRefusalMeansDashboardManaged(t *testing.T) {
	c, _ := fbServer(t, fbSrc{}, func(w http.ResponseWriter, r *http.Request) {
		graphErr(w, 403, `{"error":{"code":200,"message":"Requires pages_manage_metadata permission"}}`)
	})
	if ok, err := c.SubscribedApps(context.Background(), 1); err != nil || !ok {
		t.Fatalf("SubscribedApps = %v, %v; want true, nil", ok, err)
	}
	if err := c.Subscribe(context.Background(), 1); err != nil {
		t.Fatalf("Subscribe = %v, want nil", err)
	}
}

func TestFacebook_OtherSubscribeErrorsStay(t *testing.T) {
	c, _ := fbServer(t, fbSrc{}, func(w http.ResponseWriter, r *http.Request) {
		graphErr(w, 500, `{"error":{"code":2,"message":"temporary"}}`)
	})
	if _, err := c.SubscribedApps(context.Background(), 1); err == nil {
		t.Fatal("SubscribedApps: want the error")
	}
	if err := c.Subscribe(context.Background(), 1); err == nil {
		t.Fatal("Subscribe: want the error")
	}
}

func TestInstagram_PermissionRefusalIsAnError(t *testing.T) {
	c, _ := fbServer(t, tokSrc{}, func(w http.ResponseWriter, r *http.Request) {
		graphErr(w, 403, `{"error":{"code":200,"message":"no"}}`)
	})
	if err := c.Subscribe(context.Background(), 1); err == nil {
		t.Fatal("an Instagram Login account must still see the refusal")
	}
}
