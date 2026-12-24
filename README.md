# magiclink

[![CI](https://github.com/lavluda/magiclink/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/lavluda/magiclink/actions/workflows/test.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/lavluda/magiclink.svg)](https://pkg.go.dev/github.com/lavluda/magiclink)
[![Version](https://img.shields.io/github/v/tag/lavluda/magiclink?label=version&sort=semver)](https://github.com/lavluda/magiclink/tags)
[![Go version](https://img.shields.io/github/go-mod/go-version/lavluda/magiclink)](https://github.com/lavluda/magiclink/blob/main/go.mod)
[![License](https://img.shields.io/github/license/lavluda/magiclink)](https://github.com/lavluda/magiclink/blob/main/LICENSE)
[![Open issues](https://img.shields.io/github/issues/lavluda/magiclink)](https://github.com/lavluda/magiclink/issues)

Magic links for [go.laravel.com](https://go.laravel.com): links that expire, have a
limited number of visits, and do a signed action, such as a sign-in from an e-mail.

It uses the `magic_links` table, the link format and the signature of the PHP package
[cesargb/laravel-magiclink](https://github.com/cesargb/laravel-magiclink) (MIT license),
version 2.28. A PHP and a Go application can share the table.

```sh
go get github.com/lavluda/magiclink
```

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
a scheduled command.

## Actions

The package signs the type and the value of an action and does not read them. Your
application chooses the types and does the action.

`Open` also checks and returns the actions that PHP signed. Their type is a PHP class,
such as `MagicLink\Actions\LoginAction`, and their value is the `serialize()` text of the
object. The package does not decode it. PHP refuses a type that is not one of its classes,
so a link with a type such as `go:login` works in Go only.

## Security

- `Open` returns nothing from an action before its signature is good.
- `Visit` counts in one statement. Do the action only when it reports true, then two
  requests cannot both use the last visit.
- The token is stored as plain text, as the PHP package does. Who can read the table can
  use the links.
- The signature covers the value and then the type, without a separator. This is the PHP
  format. Do not let a visitor choose the end of a value.

## Not supported

- Access codes: a protected link gives `ErrProtected`
- The default route, the events and the rate limit of the PHP package
- Another table name or token length

This is not an official project of the PHP package and it has had no security audit.

## Tests

The tests use SQLite in memory and actions that PHP signed with a dummy key. To let PHP
open an action that Go signed, name the autoload file of a PHP project with the package:

```sh
MAGICLINK_AUTOLOAD=/path/to/vendor/autoload.php go test ./...
```

Requires Go 1.27 or later. MIT license.
