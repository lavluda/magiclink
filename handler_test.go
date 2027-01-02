package magiclink_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/rate"
	"go.laravel.com/routing"
	"go.laravel.com/storage"
	"go.laravel.com/web"
	"go.laravel.com/webtest"

	"github.com/lavluda/magiclink"
	"github.com/lavluda/magiclink/migrations"
)

// newSite starts an application with the package's own table, a route and listeners.
// MAGICLINK_MYSQL_URL runs the tests on a MySQL database, which they empty.
func newSite(t *testing.T, h magiclink.Handler, listeners ...laravel.Listener) *laraveltest.Client {
	t.Helper()
	address := "sqlite::memory:"
	if mysqlURL := os.Getenv("MAGICLINK_MYSQL_URL"); mysqlURL != "" {
		address = mysqlURL
	}
	app := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver, mysql.Driver},
		Migrations: migrations.All,
		Listeners:  listeners,
		Views:      fstest.MapFS{"private.html": {Data: []byte("<p>for {{.name}}</p>")}},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/magiclink/{token}", h.Serve)
		}},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": address, "APP_KEY": testKey()}), laraveltest.RefreshDatabase, laraveltest.FakeDisk("local"))
	return app.WithoutRedirects()
}

func path(link *magiclink.Link) string { return link.URL("/magiclink") }

func must(t *testing.T) func(magiclink.Action, error) magiclink.Action {
	return func(action magiclink.Action, err error) magiclink.Action {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return action
	}
}

func store(t *testing.T, ctx context.Context, links *magiclink.Links, action magiclink.Action, limits magiclink.Limits) *magiclink.Link {
	t.Helper()
	link, err := links.Create(ctx, action, limits)
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func TestHandlerVisits(t *testing.T) {
	links := magiclink.New(testKey(), "")
	app := newSite(t, magiclink.Handler{Links: links})
	ctx := app.Context()
	link := store(t, ctx, links, magiclink.HTML("<b>hello</b>"), magiclink.Limits{MaxVisits: number(1)})

	app.Head(path(link)).AssertStatus(http.StatusOK)
	app.Get(path(link)).AssertStatus(http.StatusOK).AssertSee("hello")
	app.Head(path(link)).AssertStatus(http.StatusNotFound)
	app.Get(path(link)).AssertStatus(http.StatusForbidden)
	app.Get("/magiclink/abc").AssertStatus(http.StatusForbidden)

	other := store(t, ctx, links, magiclink.Action{Type: `App\Actions\Other`, Value: "O:1"}, magiclink.Limits{MaxVisits: number(1)})
	app.Get(path(other)).AssertStatus(419)
	if got, err := links.Get(ctx, other.Secret()); err != nil || got.NumVisits != 0 {
		t.Errorf("an unknown action used a visit: %+v, %v", got, err)
	}
	forged := store(t, ctx, magiclink.New("another key", ""), magiclink.HTML("forged"), magiclink.Limits{})
	app.Get(path(forged)).AssertStatus(419)
}

func TestHandlerInvalid(t *testing.T) {
	app := newSite(t, magiclink.Handler{Links: magiclink.New(testKey(), ""), Invalid: func(*web.Request) *web.Response {
		return web.Redirect("/expired").WithStatus(http.StatusMovedPermanently)
	}})
	app.Get("/magiclink/abc").AssertStatus(http.StatusMovedPermanently).AssertHeader("Location", "/expired")
}

func TestHandlerActions(t *testing.T) {
	links := magiclink.New(testKey(), "")
	var user string
	var remembered bool
	app := newSite(t, magiclink.Handler{
		Links: links,
		Login: func(_ *web.Request, id string, remember bool) error {
			if id == "gone" {
				return web.Errorf(http.StatusForbidden, "no such user")
			}
			user, remembered = id, remember
			return nil
		},
		Actions: map[string]magiclink.ActionFunc{"go:echo": func(_ *web.Request, link *magiclink.Link, value string) *web.Response {
			return web.Text(link.ID + " " + value)
		}},
	})
	ctx, ok := app.Context(), must(t)
	if err := storage.Put(ctx, "private/a.txt", []byte("content")); err != nil {
		t.Fatal(err)
	}
	visit := func(action magiclink.Action) (string, *webtest.Response) {
		link := store(t, ctx, links, action, magiclink.Limits{})
		res := app.Get(path(link))
		return link.ID, res
	}

	target := ok(magiclink.Redirect("https://app.example.com/home"))
	if _, res := visit(ok(magiclink.Login("42", true, target))); res.Status != 302 ||
		res.Header.Get("Location") != "https://app.example.com/home" || user != "42" || !remembered {
		t.Errorf("login: %d %v, user %q", res.Status, res.Header, user)
	}
	if _, res := visit(ok(magiclink.Login("gone", false, target))); res.Status != http.StatusForbidden {
		t.Errorf("refused login: %d", res.Status)
	}
	file := magiclink.File{Path: "private/a.txt", Name: "é b.txt", Headers: map[string]string{"X-Test": "1"}}
	for kind, action := range map[string]magiclink.Action{"attachment": ok(magiclink.Download(file)), "inline": ok(magiclink.Inline(file))} {
		_, res := visit(action)
		if d := res.Header.Get("Content-Disposition"); res.Status != 200 || !strings.HasPrefix(d, kind) ||
			!strings.Contains(d, "%C3%A9") || res.Header.Get("X-Test") != "1" {
			t.Errorf("%s: %d %v", kind, res.Status, res.Header)
		}
	}
	if _, res := visit(ok(magiclink.View("private", map[string]string{"name": "Ann"}))); res.Status != 200 || !strings.Contains(res.Body, "for Ann") {
		t.Errorf("view: %d %s", res.Status, res.Body)
	}
	link := store(t, ctx, links, magiclink.Action{Type: "go:echo", Value: "hi"}, magiclink.Limits{})
	app.Get(path(link)).AssertOK().AssertSee(link.ID + " hi")
}

func TestAccessCode(t *testing.T) {
	links := magiclink.New(testKey(), "")
	app := newSite(t, magiclink.Handler{Links: links})
	ctx := app.Context()
	link := store(t, ctx, links, magiclink.HTML("private"), magiclink.Limits{MaxVisits: number(1)})
	other := store(t, ctx, links, magiclink.HTML("other"), magiclink.Limits{})
	for _, l := range []*magiclink.Link{link, other} {
		if err := links.Protect(ctx, l, "secret"); err != nil {
			t.Fatal(err)
		}
	}
	if err := links.Protect(ctx, link, ""); err == nil {
		t.Error("an empty code")
	}

	if _, err := links.Find(ctx, link.Secret()); !errors.Is(err, magiclink.ErrProtected) {
		t.Errorf("Find: %v", err)
	}
	if _, err := links.FindProtected(ctx, link.Secret(), "wrong"); !errors.Is(err, magiclink.ErrProtected) {
		t.Errorf("wrong code: %v", err)
	}
	if _, err := links.FindProtected(ctx, link.Secret(), "secret"); err != nil {
		t.Errorf("right code: %v", err)
	}

	// Hash::check of Laravel refuses another prefix.
	if !strings.HasPrefix(*link.AccessCode, "$2y$") {
		t.Errorf("hash %.4s", *link.AccessCode)
	}

	app.Get(path(link)).AssertStatus(http.StatusForbidden).AssertSee("Enter access code").AssertDontSee("is wrong")
	app.Get(path(link) + "?access-code=wrong").AssertStatus(http.StatusForbidden).AssertSee("is wrong")
	res := app.Get(path(link) + "?access-code=secret")
	res.AssertStatus(http.StatusFound)
	if to, _ := url.Parse(res.Header.Get("Location")); to.RawQuery != "" {
		t.Errorf("the code stays in the address: %s", to)
	}
	// The cookie of one link does not open another.
	app.Get(path(other)).AssertStatus(http.StatusForbidden)
	app.Get(path(link)).AssertOK().AssertSee("private")
	app.Get(path(link)).AssertStatus(http.StatusForbidden)

	// password_hash('secret', PASSWORD_BCRYPT) of PHP.
	php := "$2y$04$5n0vZyZu6q1Es9hxUgyG4uVo0Tslh.4hb77jSKw0HXtwP7i13eW0W"
	if l := (&magiclink.Link{AccessCode: &php}); !l.CheckCode("secret") || l.CheckCode("Secret") {
		t.Error("a hash of PHP")
	}
}

// The sixth try gets no answer about the code, also when it is right.
func TestAccessCodeLimit(t *testing.T) {
	links := magiclink.New(testKey(), "")
	app := newSite(t, magiclink.Handler{Links: links})
	ctx := app.Context()
	link := store(t, ctx, links, magiclink.HTML("private"), magiclink.Limits{})
	other := store(t, ctx, links, magiclink.HTML("other"), magiclink.Limits{})
	for _, l := range []*magiclink.Link{link, other} {
		if err := links.Protect(ctx, l, "secret"); err != nil {
			t.Fatal(err)
		}
	}
	right, wrong := path(link)+"?access-code=secret", path(link)+"?access-code=wrong"

	// A visitor without the whole link uses no tries of its owner.
	for range 10 {
		app.Get("/magiclink/" + link.ID + ":guess?access-code=wrong").AssertStatus(http.StatusForbidden)
	}
	// A cookie that this application did not write is no try and opens nothing.
	forged := app.WithHeader("Cookie", "magic-link-access-code="+url.QueryEscape(link.ID+"|secret"))
	for range 10 {
		forged.Get(path(link)).AssertStatus(http.StatusForbidden).AssertSee("Enter access code")
	}

	// A right code clears the count.
	for range 2 {
		for range 4 {
			app.Get(wrong).AssertStatus(http.StatusForbidden)
		}
		app.Get(right).AssertStatus(http.StatusFound)
	}
	for range 5 {
		app.Get(wrong).AssertStatus(http.StatusForbidden)
	}
	app.Get(wrong).AssertStatus(http.StatusTooManyRequests).AssertHeader("Retry-After", "60")
	app.Get(right).AssertStatus(http.StatusTooManyRequests)

	// The cookie of a right code still opens the link, and another link has its own count.
	app.Get(path(link)).AssertOK().AssertSee("private")
	app.Get(path(other) + "?access-code=secret").AssertStatus(http.StatusFound)

	app.Travel(time.Minute)
	app.Get(wrong).AssertStatus(http.StatusForbidden)
	app.Get(wrong).AssertStatus(http.StatusTooManyRequests)
	app.Travel(5 * time.Minute)
	app.Get(right).AssertStatus(http.StatusFound)
}

func TestAccessCodeLimitInParallel(t *testing.T) {
	links := magiclink.New(testKey(), "")
	app := newSite(t, magiclink.Handler{Links: links})
	ctx := app.Context()
	link := store(t, ctx, links, magiclink.HTML("private"), magiclink.Limits{})
	if err := links.Protect(ctx, link, "secret"); err != nil {
		t.Fatal(err)
	}
	var compared, refused atomic.Int64
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			switch res := app.Get(path(link) + "?access-code=wrong"); res.Status {
			case http.StatusForbidden:
				compared.Add(1)
			case http.StatusTooManyRequests:
				refused.Add(1)
			default:
				t.Errorf("status %d", res.Status)
			}
		})
	}
	wg.Wait()
	if compared.Load() != 5 || refused.Load() != 35 {
		t.Errorf("%d codes compared, %d refused", compared.Load(), refused.Load())
	}
}

// The cache is a table that does not exist, so no try can be counted.
func TestAccessCodeWithoutCache(t *testing.T) {
	t.Setenv("CACHE_STORE", "database")
	links := magiclink.New(testKey(), "")
	app := newSite(t, magiclink.Handler{Links: links})
	ctx := app.Context()
	link := store(t, ctx, links, magiclink.HTML("private"), magiclink.Limits{})
	if err := links.Protect(ctx, link, "secret"); err != nil {
		t.Fatal(err)
	}
	app.Get(path(link) + "?access-code=secret").AssertStatus(http.StatusInternalServerError)
	app.Get(path(link)).AssertStatus(http.StatusForbidden).AssertSee("Enter access code")
}

func TestFindProtectedExample(t *testing.T) {
	links := magiclink.New(testKey(), "")
	ctx := newSite(t, magiclink.Handler{Links: links}).Context()
	open := store(t, ctx, links, magiclink.HTML(""), magiclink.Limits{})
	link := store(t, ctx, links, magiclink.HTML(""), magiclink.Limits{})
	if err := links.Protect(ctx, link, "secret"); err != nil {
		t.Fatal(err)
	}
	try := func(times int, l *magiclink.Link, code string, want error) {
		t.Helper()
		for range times {
			if _, err := findLimited(ctx, links, l.Secret(), code); !errors.Is(err, want) {
				t.Fatalf("code %q: %v, want %v", code, err, want)
			}
		}
	}
	// A link without a code and a visit without a code use no tries.
	try(10, open, "", nil)
	try(10, open, "any", nil)
	try(10, link, "", magiclink.ErrProtected)
	// A right code clears the count.
	try(4, link, "wrong", magiclink.ErrProtected)
	try(1, link, "secret", nil)
	try(5, link, "wrong", magiclink.ErrProtected)
	_, err := findLimited(ctx, links, link.Secret(), "secret")
	if _, ok := errors.AsType[*rate.TooManyAttemptsError](err); !ok {
		t.Errorf("the sixth try: %v", err)
	}
}

func TestEventsAndDeletes(t *testing.T) {
	var created, visited, deleted []string
	links := magiclink.New(testKey(), "", magiclink.WithTokenLength(300), magiclink.WithDeleteExpired())
	app := newSite(t, magiclink.Handler{Links: links},
		laravel.Listen(func(_ context.Context, e magiclink.Created) error { created = append(created, e.Link.ID); return nil }),
		laravel.Listen(func(_ context.Context, e magiclink.Visited) error { visited = append(visited, e.ID); return nil }),
		laravel.Listen(func(_ context.Context, e magiclink.Deleted) error { deleted = append(deleted, e.Link.ID); return nil }))
	ctx := app.Context()

	old := store(t, ctx, links, magiclink.HTML(""), magiclink.Limits{Lifetime: time.Minute})
	if len(old.Token) != 255 {
		t.Errorf("token length %d", len(old.Token))
	}
	if ok, err := links.Visit(ctx, old.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	app.Travel(2 * time.Minute)
	fresh := store(t, ctx, links, magiclink.HTML(""), magiclink.Limits{})
	got, _ := json.Marshal([][]string{created, visited, deleted})
	want, _ := json.Marshal([][]string{{old.ID, fresh.ID}, {old.ID}, {old.ID}})
	if string(got) != string(want) {
		t.Errorf("events %s, want %s", got, want)
	}
	if err := links.DeleteAll(ctx); err != nil {
		t.Fatal(err)
	}
	app.AssertDatabaseEmpty("magic_links")
}

func TestVisitWithoutLimitPassesTheColumnMaximum(t *testing.T) {
	links := magiclink.New(testKey(), "")
	app := newSite(t, magiclink.Handler{Links: links})
	ctx := app.Context()
	link := store(t, ctx, links, magiclink.HTML(""), magiclink.Limits{})
	if _, err := db.Table("magic_links").WhereEq("id", link.ID).Update(ctx, db.Values{"num_visits": 254}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if ok, err := links.Visit(ctx, link.ID); !ok || err != nil {
			t.Fatalf("visit: %v, %v", ok, err)
		}
	}
	if got, err := links.Get(ctx, link.Secret()); err != nil || got.NumVisits != 255 {
		t.Errorf("link: %+v, %v", got, err)
	}
}

func TestWithTable(t *testing.T) {
	links := magiclink.New(testKey(), "", magiclink.WithTable("auth_links"))
	app := newSite(t, magiclink.Handler{Links: links})
	if os.Getenv("MAGICLINK_MYSQL_URL") != "" {
		t.Skip("the renamed table would stay in the MySQL database")
	}
	ctx := app.Context()
	if _, err := db.Exec(ctx, "alter table magic_links rename to auth_links"); err != nil {
		t.Fatal(err)
	}
	link := store(t, ctx, links, magiclink.HTML("renamed"), magiclink.Limits{})
	app.Get(path(link)).AssertOK().AssertSee("renamed")
}
