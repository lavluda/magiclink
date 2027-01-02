package magiclink

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.laravel.com/crypt"
	"go.laravel.com/rate"
	"go.laravel.com/web"
)

const (
	codeInput  = "access-code"
	codeCookie = "magic-link-access-code"
)

// codeLimit is the default of the PHP package.
var codeLimit = rate.Per(5, 5*time.Minute)

// Handler answers the visits of links, as the route and the middleware of the PHP
// package do. Register its Serve method on a GET route with a {token} parameter:
//
//	h := magiclink.Handler{Links: links}
//	route.Get("/magiclink/{token}", h.Serve)
//
// A HEAD request, such as that of an e-mail scanner, gets 200 or 404 and counts no
// visit. An action of an unknown type or with a wrong signature gets 419 and counts
// no visit.
//
// A link takes 5 tries of its access code, and one more after each minute. Further
// tries get 429 with Retry-After, and the code is not compared. A right code clears
// the count, and its cookie opens the link also while the limit is reached.
//
// The count is in the cache of the application. Use one that all servers share, such as
// redis or database. The default, CACHE_STORE=memory, counts in each process and starts
// again at a restart. With CACHE_STORE=discard there is no limit. When the cache fails, a
// typed code gets 500 and is not compared. Do not run Serve inside db.Transaction: with
// the database cache a rollback also undoes the count.
type Handler struct {
	Links *Links
	// Actions do the actions of the application, by type. They come before the
	// actions of this package.
	Actions map[string]ActionFunc
	// Login signs a user in for the action Login, for example with auth.Login. An
	// error stops the action.
	Login func(r *web.Request, userID string, remember bool) error
	// Invalid answers a visit without a valid link; nil means 403.
	Invalid web.Handler
	// AskCode shows the form for the access code. The form sends the code as the
	// query parameter "access-code" to the same address. Nil means a plain page.
	AskCode func(r *web.Request, wrong bool) *web.Response
}

// ActionFunc does an action. The value is that of the Action.
type ActionFunc func(r *web.Request, link *Link, value string) *web.Response

// Serve answers one visit.
func (h Handler) Serve(r *web.Request) *web.Response {
	secret, err := url.PathUnescape(r.PathValue("token"))
	if err != nil {
		secret = ""
	}
	link, err := h.Links.findValid(r, secret)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return web.Fail(err)
	}
	if r.Method == http.MethodHead {
		if link == nil {
			return web.NoContent().WithStatus(http.StatusNotFound)
		}
		return web.NoContent().WithStatus(http.StatusOK)
	}
	if link == nil {
		return h.invalid(r)
	}
	if res := h.checkCode(r, link); res != nil {
		return res
	}

	action, err := h.Links.Open(link)
	if errors.Is(err, ErrSignature) || err == nil && !h.knows(action.Type) {
		return web.JSON(map[string]string{
			"message": "This magic link is no longer valid. Please request a new one.",
			"code":    "legacy_action_format",
		}).WithStatus(419)
	}
	if err != nil {
		return web.Fail(err)
	}
	visited, err := h.Links.Visit(r, link.ID)
	if err != nil {
		return web.Fail(err)
	}
	if !visited {
		return h.invalid(r)
	}
	return h.run(r, link, action)
}

func (h Handler) invalid(r *web.Request) *web.Response {
	if h.Invalid != nil {
		return h.Invalid(r)
	}
	return web.Text("forbidden").WithStatus(http.StatusForbidden)
}

func (h Handler) knows(typeName string) bool {
	switch typeName {
	case typeLogin, typeRedirect, typeHTML, typeView, typeDownload, typeInline:
		return true
	}
	return h.Actions[typeName] != nil
}

func (h Handler) run(r *web.Request, link *Link, action Action) *web.Response {
	if do := h.Actions[action.Type]; do != nil {
		return do(r, link, action.Value)
	}
	switch action.Type {
	case typeLogin:
		return h.login(r, link, action.Value)
	case typeRedirect:
		return redirect(action.Value)
	case typeHTML:
		return web.HTML(action.Value)
	case typeView:
		return render(action.Value)
	case typeDownload:
		return send(r, action.Value, false)
	case typeInline:
		return send(r, action.Value, true)
	}
	return web.Fail(fmt.Errorf("magiclink: unknown action type %q", action.Type))
}

func (h Handler) login(r *web.Request, link *Link, value string) *web.Response {
	var data loginData
	if err := json.Unmarshal([]byte(value), &data); err != nil {
		return web.Fail(err)
	}
	if h.Login == nil {
		return web.Fail(errors.New("magiclink: Handler.Login is not set"))
	}
	if err := h.Login(r, data.UserID, data.Remember); err != nil {
		return web.Fail(err)
	}
	return h.run(r, link, data.Then)
}

// checkCode returns nil when the visitor may go on. A right code from the form goes
// into an encrypted cookie, and a redirect takes it out of the address.
func (h Handler) checkCode(r *web.Request, link *Link) *web.Response {
	if link.AccessCode == nil {
		return nil
	}
	typed := r.URL.Query().Get(codeInput)
	if typed != "" {
		// Count before the comparison, so that parallel tries cannot pass the limit.
		key := "magiclink-access-code:" + link.ID
		if _, err := rate.Attempt(r, key, codeLimit); err != nil {
			return web.Fail(err)
		}
		if link.CheckCode(typed) {
			sealed, err := crypt.EncryptString(r, link.ID+"|"+typed)
			if err != nil {
				return web.Fail(err)
			}
			if err := rate.Clear(r, key); err != nil {
				r.Report(err) // the code is right, so the visitor may go on
			}
			return web.Redirect(r.URL.EscapedPath()).WithCookie(&http.Cookie{
				Name: codeCookie, Value: sealed, Path: "/", HttpOnly: true, Secure: r.IsSecure(), SameSite: http.SameSiteLaxMode,
			})
		}
	}
	if sealed := r.CookieValue(codeCookie); sealed != "" && typed == "" {
		text, err := crypt.DecryptString(r, sealed)
		if errors.Is(err, crypt.ErrMissingKey) {
			return web.Fail(err)
		}
		// Another error means a cookie that this application did not write. Without
		// APP_KEY nobody can make one, so a cookie is no way to guess and is not counted.
		if code, ok := strings.CutPrefix(text, link.ID+"|"); err == nil && ok && link.CheckCode(code) {
			return nil
		}
	}
	if h.AskCode != nil {
		return h.AskCode(r, typed != "")
	}
	return askCode(typed != "")
}

var codePage = template.Must(template.New("code").Parse(`<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Password protected</title></head>
<body>
<h1>Enter access code</h1>
<form method="GET">
<label>Access code <input type="password" name="access-code" autocomplete="off" required autofocus></label>
{{if .}}<p role="alert">Access code is wrong</p>{{end}}
<button type="submit">Continue</button>
</form>
</body>
</html>
`))

func askCode(wrong bool) *web.Response {
	var page strings.Builder
	if err := codePage.Execute(&page, wrong); err != nil {
		return web.Fail(err)
	}
	return web.HTML(page.String()).WithStatus(http.StatusForbidden)
}
