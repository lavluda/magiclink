# magiclink

[![CI](https://github.com/lavluda/magiclink/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/lavluda/magiclink/actions/workflows/test.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/lavluda/magiclink.svg)](https://pkg.go.dev/github.com/lavluda/magiclink)
[![Version](https://img.shields.io/github/v/tag/lavluda/magiclink?label=version&sort=semver)](https://github.com/lavluda/magiclink/tags)
[![Go version](https://img.shields.io/github/go-mod/go-version/lavluda/magiclink)](https://github.com/lavluda/magiclink/blob/main/go.mod)
[![License](https://img.shields.io/github/license/lavluda/magiclink)](https://github.com/lavluda/magiclink/blob/main/LICENSE)
[![Open issues](https://img.shields.io/github/issues/lavluda/magiclink)](https://github.com/lavluda/magiclink/issues)

**Magic links for go.laravel.com, compatible with cesargb/laravel-magiclink.**

[Install](#install) · [Quick start](#quick-start) · [Handler](#handler) · [Access codes](#access-codes) · [Events](#events) · [Actions](#actions) · [Security](#security) · [Not supported](#not-supported) · [License](#license)

Magic links for [go.laravel.com](https://go.laravel.com): links that expire, have a
limited number of visits, and do a signed action, such as a sign-in from an e-mail.

It uses the `magic_links` table, the link format and the signature of the PHP package
[cesargb/laravel-magiclink](https://github.com/cesargb/laravel-magiclink) (MIT license),
versions 2.28 and 2.29. A PHP and a Go application can share the table. Use 2.29.1 or later
in PHP: older versions have
[known security faults](https://github.com/cesargb/laravel-magiclink/security/advisories).

## Install

```sh
go get github.com/lavluda/magiclink
```

Requires Go 1.27 or later.

## Quick start

```go
links := magiclink.New(appKey, "") // APP_KEY and the name of the database connection

// Make a link for one hour and one visit.
one := int64(1)
link, err := links.Create(ctx,
	magiclink.Action{Type: "go:login", Value: "42"},
	magiclink.Limits{Lifetime: time.Hour, MaxVisits: &one})
url := link.URL("https://app.example.com/magiclink")

// The visitor opens /magiclink/{token}. The parameter must be URL decoded.
link, err = links.Find(ctx, token)
if errors.Is(err, magiclink.ErrNotFound) {
	// unknown, expired, or no visits left
}
action, err := links.Open(link)
if ok, err := links.Visit(ctx, link.ID); err == nil && ok && action.Type == "go:login" {
	// sign in the user action.Value
}
```

`Create` keeps the old links. Delete them with `links.DeleteExpired(ctx)`, for example in
a scheduled command, or pass `magiclink.WithDeleteExpired()` to `New`.

A zero `Lifetime` means that the link does not expire. PHP uses 72 hours when you name no
lifetime: that is `magiclink.DefaultLifetime`.

`New` also takes `WithTable(name)` and `WithTokenLength(length)`. The package `migrations`
makes the table. Leave it out when the PHP application made the table.

## Handler

`Handler` answers the visits and does the actions, as the route and middleware of PHP do:

```go
h := magiclink.Handler{
	Links: links,
	Login: func(r *web.Request, userID string, remember bool) error {
		user, err := findUser(r, userID)
		if err != nil {
			return err
		}
		return auth.Login(r, user, remember)
	},
	Actions: map[string]magiclink.ActionFunc{"go:welcome": welcome}, // your own actions
}
route.Get("/magiclink/{token}", h.Serve).Middleware(middleware.ThrottlePerMinute(100))
```

| PHP action | Go |
| --- | --- |
| `LoginAction` | `Login(userID, remember, then)`, with `then` the next action |
| `ResponseAction` | `Redirect(to)`, `HTML(text)` |
| `ViewAction` | `View(name, data)`; the data goes through JSON |
| `DownloadFileAction`, `InlineFileAction` | `Download(File{...})`, `Inline(File{...})` |
| `ControllerAction`, closures, custom actions | an entry of `Handler.Actions` |

Set `Handler.Invalid` to change the answer to an invalid link, which is 403.

## Access codes

```go
err := links.Protect(ctx, link, "secret")
link, err = links.FindProtected(ctx, token, code) // ErrProtected for a wrong code
```

`FindProtected` does not limit the tries. If you call it yourself, count each try first, as
[`example_test.go`](https://github.com/lavluda/magiclink/blob/main/example_test.go) shows.
`CheckCode` does not limit them either.

`Handler` limits them, as PHP does: a link takes 5 tries, and one more after each minute. Further
tries get 429 with a `Retry-After` header, also with the right code. A right code clears the
count, and a visitor who typed it before can still open the link.

- The count is in the cache of the application. Use one that all servers share:
  `CACHE_STORE=redis` or `database`.
- The default, `memory`, counts in each process: every server gives 5 tries, and a restart gives
  them back.
- **With `CACHE_STORE=discard` there is no limit**, and no error tells you so.
- When the cache fails, a typed code gets 500 and is not checked.
- Count outside `db.Transaction`. With the `database` cache a rollback also undoes the count.
- Anyone with the whole link can use up its tries. Others cannot.
- PHP and Go count apart, so a link that both serve has 5 tries in each.

`Handler` asks for the code with a plain page, or with `Handler.AskCode`. As in PHP, the
form sends the code in the address, so it can be in the access log of the server.

## Events

`Created`, `Visited` and `Deleted`. `DeleteExpired` deletes the links one by one when the
application listens for `Deleted`, and with one statement when it does not.

## Actions

`Links` signs the type and the value of an action and does not read them. Without `Handler`,
your application chooses the types and does the action.

`Open` also checks and returns the actions that PHP signed. Their type is a PHP class,
such as `MagicLink\Actions\LoginAction`, and their value is the `serialize()` text of the
object. The package does not decode it. PHP refuses a type that is not one of its classes,
so a link with a type such as `go:login` works in Go only.

## Security

- `Open` returns nothing from an action before its signature is good.
- `Visit` counts in one statement. Do the action only when it reports true, then two
  requests cannot both use the last visit.
- This package reads and writes `available_at` in UTC. PHP uses `app.timezone`, so that must be
  `UTC` (the default). If not, links expire hours too early or too late.
- The token is stored as plain text, as the PHP package does. Who can read the table can
  use the links.
- The signature covers the value and then the type, without a separator. This is the PHP
  format. Do not let a visitor choose the end of a value.

## Not supported

- Doing an action that PHP made, such as a serialized `LoginAction` or closure: `Handler`
  answers 419 and counts no visit
- `magiclink:migrate` and `allowed_classes`: they concern PHP `serialize()` text only
- PHP configuration and `MAGICLINK_*` variables: use the options and fields above

This is not an official project of the PHP package and it has had no security audit.

There is also a [Rust version](https://github.com/lavluda/magiclink-rs).

## Tests

The tests use SQLite in memory and actions that PHP signed with a dummy key. To let PHP
open an action that Go signed, name the autoload file of a PHP project with the package:

```sh
MAGICLINK_AUTOLOAD=/path/to/vendor/autoload.php go test ./...
```

Some tests also run on an empty MySQL database when `MAGICLINK_MYSQL_URL` names one.

## Contributing

Bug reports and pull requests are welcome. For a large change, please
[open an issue](https://github.com/lavluda/magiclink/issues) first. Run `go test ./...` before you send a pull request.

## License

[MIT](https://github.com/lavluda/magiclink/blob/main/LICENSE)
