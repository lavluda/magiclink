package magiclink_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"

	"github.com/lavluda/magiclink"
)

// testKey is a dummy application key: the bytes 0 to 31.
func testKey() string {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return "base64:" + base64.StdEncoding.EncodeToString(key)
}

// newApp starts an application on an empty in-memory database.
func newApp(t *testing.T) *laraveltest.Client {
	t.Helper()
	app := laraveltest.New(t, laravel.Options{Drivers: []db.Driver{sqlite.Driver}},
		laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}))
	// "collate nocase" and the limit of num_visits (an unsigned tinyint) are as in MySQL.
	if _, err := db.Exec(app.Context(), `create table magic_links (id text primary key, token text collate nocase not null,
		action text not null, num_visits integer not null default 0 check (num_visits <= 255), max_visits integer, available_at timestamp,
		created_at timestamp, updated_at timestamp, access_code text)`); err != nil {
		t.Fatal(err)
	}
	return app
}

func create(t *testing.T, ctx context.Context, links *magiclink.Links, limits magiclink.Limits) *magiclink.Link {
	t.Helper()
	link, err := links.Create(ctx, magiclink.Action{Type: "go:login", Value: `{"user":42}`}, limits)
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func number(n int64) *int64 { return &n }

func TestCreateFindOpenVisit(t *testing.T) {
	ctx, links := newApp(t).Context(), magiclink.New(testKey(), "")
	link := create(t, ctx, links, magiclink.Limits{Lifetime: time.Hour, MaxVisits: number(2)})

	address, err := url.Parse(link.URL("https://app.example.com/magiclink/"))
	if err != nil {
		t.Fatal(err)
	}
	secret, ok := strings.CutPrefix(address.Path, "/magiclink/")
	if !ok || secret != link.Secret() || len(link.ID) != 36 || len(link.Token) != 64 || !strings.Contains(address.String(), "%3A") {
		t.Fatalf("address: %s", address)
	}

	for visit := range 2 {
		found, err := links.Find(ctx, secret)
		if err != nil || found.NumVisits != int64(visit) || !found.AvailableAt.Equal(*link.AvailableAt) {
			t.Fatalf("visit %d: %+v, %v", visit, found, err)
		}
		if action, err := links.Open(found); err != nil || action.Type != "go:login" || action.Value != `{"user":42}` {
			t.Fatalf("action: %+v, %v", action, err)
		}
		if ok, err := links.Visit(ctx, link.ID); !ok || err != nil {
			t.Fatalf("visit %d: %v, %v", visit, ok, err)
		}
	}
	if _, err := links.Find(ctx, secret); !errors.Is(err, magiclink.ErrNotFound) {
		t.Errorf("no visits left: %v", err)
	}
	if ok, err := links.Visit(ctx, link.ID); ok || err != nil {
		t.Errorf("a visit too many: %v, %v", ok, err)
	}
}

func TestConcurrentVisitsKeepTheLimit(t *testing.T) {
	ctx, links := newApp(t).Context(), magiclink.New(testKey(), "")
	link := create(t, ctx, links, magiclink.Limits{MaxVisits: number(3)})
	var counted atomic.Int64
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			ok, err := links.Visit(ctx, link.ID)
			if err != nil {
				t.Error(err)
			}
			if ok {
				counted.Add(1)
			}
		})
	}
	wg.Wait()
	if n := counted.Load(); n != 3 {
		t.Errorf("%d visits, want 3", n)
	}
}

// PHP ignores the overflow of num_visits for a link without a limit.
func TestVisitWithoutLimitGoesOnWhenTheColumnIsFull(t *testing.T) {
	ctx, links := newApp(t).Context(), magiclink.New(testKey(), "")
	link := create(t, ctx, links, magiclink.Limits{})
	if _, err := db.Table("magic_links").WhereEq("id", link.ID).Update(ctx, db.Values{"num_visits": 254}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if ok, err := links.Visit(ctx, link.ID); !ok || err != nil {
			t.Fatalf("visit: %v, %v", ok, err)
		}
	}
	if found, err := links.Find(ctx, link.Secret()); err != nil || found.NumVisits != 255 {
		t.Errorf("%+v, %v", found, err)
	}
}

// PostgreSQL gives an error for a query with an id that is not a UUID, so there must be no query.
func TestFindAsksTheDatabaseOnlyForUUIDs(t *testing.T) {
	ctx, links := newApp(t).Context(), magiclink.New(testKey(), "")
	id := create(t, ctx, links, magiclink.Limits{}).ID
	if _, err := db.Exec(ctx, "drop table magic_links"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"x", id[1:], id + "\n", "{" + id + "}", "urn:uuid:" + id, strings.ReplaceAll(id, "-", ""), strings.Repeat("a", 36), "\x00" + id[1:]} {
		if _, err := links.Find(ctx, bad+":token"); !errors.Is(err, magiclink.ErrNotFound) {
			t.Errorf("Find(%q): %v", bad, err)
		}
	}
	if _, err := links.Find(ctx, id+":token"); err == nil || errors.Is(err, magiclink.ErrNotFound) {
		t.Errorf("a UUID must reach the database: %v", err)
	}
}

func TestFindRefuses(t *testing.T) {
	app, links := newApp(t), magiclink.New(testKey(), "")
	ctx := app.Context()
	link := create(t, ctx, links, magiclink.Limits{Lifetime: time.Minute})
	other := create(t, ctx, links, magiclink.Limits{})
	for _, secret := range []string{
		"", ":", link.ID, link.ID + ":", ":" + link.Token, link.ID + ":x" + link.Token, link.ID + ":" + other.Token,
		link.ID + ":" + strings.ToUpper(link.Token), link.ID + "::" + link.Token,
	} {
		if _, err := links.Find(ctx, secret); !errors.Is(err, magiclink.ErrNotFound) {
			t.Errorf("Find(%q): %v", secret, err)
		}
	}
	// PHP reads only the first two parts.
	if _, err := links.Find(ctx, link.Secret()+":more"); err != nil {
		t.Errorf("third part: %v", err)
	}

	app.Travel(2 * time.Minute)
	if _, err := links.Find(ctx, link.Secret()); !errors.Is(err, magiclink.ErrNotFound) {
		t.Errorf("expired: %v", err)
	}
	if _, err := links.Find(ctx, other.Secret()); err != nil {
		t.Errorf("no limit: %v", err)
	}

	if _, err := db.Table("magic_links").WhereEq("id", other.ID).Update(ctx, db.Values{"access_code": "hash"}); err != nil {
		t.Fatal(err)
	}
	if _, err := links.Find(ctx, other.Secret()); !errors.Is(err, magiclink.ErrProtected) {
		t.Errorf("access code: %v", err)
	}
}

func TestDeleteExpired(t *testing.T) {
	app, links := newApp(t), magiclink.New(testKey(), "")
	ctx := app.Context()
	keep := []*magiclink.Link{create(t, ctx, links, magiclink.Limits{}), create(t, ctx, links, magiclink.Limits{Lifetime: time.Hour, MaxVisits: number(1)})}
	create(t, ctx, links, magiclink.Limits{Lifetime: time.Minute})
	create(t, ctx, links, magiclink.Limits{MaxVisits: number(0)})
	app.Travel(2 * time.Minute)
	if err := links.DeleteExpired(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Table("magic_links").Count(ctx); err != nil || int(n) != len(keep) {
		t.Errorf("rows left: %d, %v", n, err)
	}
	for _, link := range keep {
		if _, err := links.Find(ctx, link.Secret()); err != nil {
			t.Errorf("a valid link is gone: %v", err)
		}
	}
}

func TestKeys(t *testing.T) {
	ctx := newApp(t).Context()
	for _, key := range []string{"", "base64:", "base64:***"} {
		links := magiclink.New(key, "")
		if _, err := links.Create(ctx, magiclink.Action{}, magiclink.Limits{}); !errors.Is(err, magiclink.ErrKey) {
			t.Errorf("Create with key %q: %v", key, err)
		}
		if _, err := links.Open(&magiclink.Link{}); !errors.Is(err, magiclink.ErrKey) {
			t.Errorf("Open with key %q: %v", key, err)
		}
	}
	// PHP reads a base64 key without padding too.
	padded := create(t, ctx, magiclink.New(testKey(), ""), magiclink.Limits{})
	if _, err := magiclink.New(strings.TrimRight(testKey(), "="), "").Open(padded); err != nil {
		t.Errorf("key without padding: %v", err)
	}
	link := create(t, ctx, magiclink.New("a plain text key", ""), magiclink.Limits{})
	if _, err := magiclink.New("a plain text key", "").Open(link); err != nil {
		t.Errorf("plain key: %v", err)
	}
	if _, err := magiclink.New(testKey(), "").Open(link); !errors.Is(err, magiclink.ErrSignature) {
		t.Errorf("other key: %v", err)
	}
}

// JSON cannot hold other bytes: the stored action would not fit its signature.
func TestCreateRefusesInvalidUTF8(t *testing.T) {
	ctx, links := newApp(t).Context(), magiclink.New(testKey(), "")
	for _, action := range []magiclink.Action{{Type: "go:login", Value: "\xff"}, {Type: "\xff", Value: "42"}} {
		if link, err := links.Create(ctx, action, magiclink.Limits{}); err == nil {
			_, err = links.Open(link)
			t.Errorf("Create(%q) made a link; Open: %v", action, err)
		}
	}
}

// testdata/php_vectors.json was written by cesargb/laravel-magiclink v2.28.0 with
// testdata/interop.php and the key of testKey.
func TestOpenPHPActions(t *testing.T) {
	data, err := os.ReadFile("testdata/php_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ Type, Value, Signed string }
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("no vectors")
	}
	links := magiclink.New(testKey(), "")
	for _, v := range vectors {
		action, err := links.Open(&magiclink.Link{SignedAction: v.Signed})
		if err != nil || action.Type != v.Type || action.Value != v.Value {
			t.Errorf("%s: %+v, %v", v.Type, action, err)
		}
		changed := strings.Replace(v.Signed, "42", "43", 1)
		if changed == v.Signed {
			changed = strings.Replace(v.Signed, "llo", "lla", 1)
		}
		if _, err := links.Open(&magiclink.Link{SignedAction: changed}); !errors.Is(err, magiclink.ErrSignature) {
			t.Errorf("%s changed: %v", v.Type, err)
		}
	}
	for _, text := range []string{"", "null", "{}", "[]", `{"type":1}`, `O:8:"stdClass":0:{}`} {
		if _, err := links.Open(&magiclink.Link{SignedAction: text}); !errors.Is(err, magiclink.ErrSignature) {
			t.Errorf("Open(%q): %v", text, err)
		}
	}
}

// MAGICLINK_AUTOLOAD names the vendor/autoload.php of a PHP project with
// cesargb/laravel-magiclink. PHP then opens an action that Go signed.
func TestPHPOpensOurAction(t *testing.T) {
	autoload := os.Getenv("MAGICLINK_AUTOLOAD")
	if autoload == "" {
		t.Skip("MAGICLINK_AUTOLOAD is not set")
	}
	const value = `a/b "héllo" <&>`
	link, err := magiclink.New(testKey(), "").Create(newApp(t).Context(), magiclink.Action{Type: "string", Value: value}, magiclink.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("php", "testdata/interop.php", "open", autoload, link.SignedAction).CombinedOutput()
	if err != nil || string(out) != value {
		t.Errorf("PHP read %q, %v", out, err)
	}
}
