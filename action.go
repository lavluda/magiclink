package magiclink

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Action is what a link does. The package signs both parts and does not read them.
type Action struct {
	// Type says how to read Value. PHP writes the class name of the action, such
	// as MagicLink\Actions\LoginAction. Use a name that is not a PHP class, such
	// as "go:login", for an action that only Go must do.
	Type string
	// Value holds the data. For a PHP class it is the serialize() text.
	Value string
}

type envelope struct {
	Type   *string `json:"type"`
	Value  string  `json:"value"`
	Signed string  `json:"signed"`
}

func (l *Links) seal(action Action) (string, error) {
	if l.keyErr != nil {
		return "", l.keyErr
	}
	// JSON would replace the invalid bytes, and then the signature is wrong.
	if !utf8.ValidString(action.Type) || !utf8.ValidString(action.Value) {
		return "", errors.New("magiclink: the action is not valid UTF-8")
	}
	out, err := json.Marshal(envelope{&action.Type, action.Value, l.sign(action)})
	if err != nil {
		return "", fmt.Errorf("magiclink: encode the action: %w", err)
	}
	return string(out), nil
}

// Open checks the signature of the action of a link and returns the action. Look
// at Type before you use Value: a link of the PHP application is valid too.
func (l *Links) Open(link *Link) (Action, error) {
	if l.keyErr != nil {
		return Action{}, l.keyErr
	}
	var e envelope
	if err := json.Unmarshal([]byte(link.SignedAction), &e); err != nil {
		return Action{}, fmt.Errorf("%w: %w", ErrSignature, err)
	}
	action := Action{Type: "string", Value: e.Value}
	if e.Type != nil {
		action.Type = *e.Type
	}
	if !hmac.Equal([]byte(l.sign(action)), []byte(e.Signed)) {
		return Action{}, ErrSignature
	}
	return action, nil
}

func (l *Links) sign(action Action) string {
	mac := hmac.New(sha256.New, l.key)
	mac.Write([]byte(action.Value + action.Type))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func parseKey(text string) ([]byte, error) {
	encoded, isBase64 := strings.CutPrefix(text, "base64:")
	key := []byte(text)
	if isBase64 {
		var err error
		// PHP reads a key without padding too.
		if key, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(encoded, "=")); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrKey, err)
		}
	}
	if len(key) == 0 {
		return nil, ErrKey
	}
	return key, nil
}
