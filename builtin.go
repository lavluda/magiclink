package magiclink

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"

	"go.laravel.com/storage"
	"go.laravel.com/web"
)

// The types of the actions that Handler does itself.
const (
	typeLogin    = "magiclink:login"
	typeRedirect = "magiclink:redirect"
	typeHTML     = "magiclink:html"
	typeView     = "magiclink:view"
	typeDownload = "magiclink:download"
	typeInline   = "magiclink:inline"
)

type loginData struct {
	UserID   string `json:"user_id"`
	Remember bool   `json:"remember"`
	Then     Action `json:"then"`
}

type redirectData struct {
	To     string `json:"to"`
	Status int    `json:"status"`
}

type viewData struct {
	Name string `json:"name"`
	Data any    `json:"data"`
}

// File is a file of a storage disk.
type File struct {
	Path string `json:"path"`
	// Name is the file name that the visitor sees; empty means that of Path.
	Name string `json:"name,omitempty"`
	// Disk names the storage disk; empty means the default one.
	Disk string `json:"disk,omitempty"`
	// Headers are added to the response.
	Headers map[string]string `json:"headers,omitempty"`
}

// Login returns an action that signs a user in with Handler.Login and then does
// another action, such as Redirect.
func Login(userID string, remember bool, then Action) (Action, error) {
	return encode(typeLogin, loginData{userID, remember, then})
}

// Redirect returns an action that sends the visitor to an address.
func Redirect(to string) (Action, error) {
	return encode(typeRedirect, redirectData{to, http.StatusFound})
}

// HTML returns an action that shows a page. The package does not escape the text.
func HTML(html string) Action { return Action{Type: typeHTML, Value: html} }

// View returns an action that renders a view. The data goes through JSON, so the
// view gets maps with the JSON names, not the Go struct.
func View(name string, data any) (Action, error) { return encode(typeView, viewData{name, data}) }

// Download returns an action that sends a file as a download.
func Download(file File) (Action, error) { return encode(typeDownload, file) }

// Inline returns an action that shows a file, such as a PDF, in the browser.
func Inline(file File) (Action, error) { return encode(typeInline, file) }

func encode(typeName string, data any) (Action, error) {
	value, err := json.Marshal(data)
	if err != nil {
		return Action{}, fmt.Errorf("magiclink: encode the action %s: %w", typeName, err)
	}
	return Action{Type: typeName, Value: string(value)}, nil
}

func redirect(value string) *web.Response {
	var data redirectData
	if err := json.Unmarshal([]byte(value), &data); err != nil {
		return web.Fail(err)
	}
	return web.Redirect(data.To).WithStatus(data.Status)
}

func render(value string) *web.Response {
	var data viewData
	if err := json.Unmarshal([]byte(value), &data); err != nil {
		return web.Fail(err)
	}
	return web.View(data.Name, data.Data)
}

func send(r *web.Request, value string, inline bool) *web.Response {
	var file File
	if err := json.Unmarshal([]byte(value), &file); err != nil {
		return web.Fail(err)
	}
	disk := storage.From(r)
	if file.Disk != "" {
		disk = storage.Use(file.Disk)
	}
	var res *web.Response
	if inline {
		res = web.DiskFile(disk, file.Path)
		if file.Name != "" {
			res.WithHeader("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": file.Name}))
		}
	} else {
		res = web.DiskDownload(disk, file.Path, file.Name)
	}
	for name, text := range file.Headers {
		res.WithHeader(name, text)
	}
	return res
}
