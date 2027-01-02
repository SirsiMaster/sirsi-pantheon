package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// validateLegacyJSON rejects duplicate object keys at every depth before the
// typed and raw-message decoders can disagree about the original contents.
func validateLegacyJSON(data []byte) error {
	if !json.Valid(data) {
		return errors.New("invalid JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value func() error
	value = func() error {
		token, err := d.Token()
		if err != nil {
			return err
		}
		delim, container := token.(json.Delim)
		if !container {
			return nil
		}
		switch delim {
		case '{':
			seen := make(map[string]struct{})
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("invalid object key")
				}
				if _, exists := seen[name]; exists {
					return errors.New("duplicate JSON object key")
				}
				seen[name] = struct{}{}
				if err := value(); err != nil {
					return err
				}
			}
		case '[':
			for d.More() {
				if err := value(); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unexpected JSON delimiter %q", delim)
		}
		_, err = d.Token()
		return err
	}
	return value()
}
