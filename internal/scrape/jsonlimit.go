package scrape

import (
	"encoding/json"
	"fmt"
	"io"
)

// MaxJSONEntries bounds the llama.cpp slots and Ollama models decoded from
// one JSON response. Real servers report a handful; millions of "{}" fit
// under MaxBodyBytes and would each become a struct and several points.
const MaxJSONEntries = 1024

// decodeArray decodes a JSON array (or null) of T from dec, one element at
// a time, and fails once it holds more than MaxJSONEntries.
func decodeArray[T any](dec *json.Decoder) ([]T, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, fmt.Errorf("want an array, got %v", tok)
	}
	var out []T
	for dec.More() {
		if len(out) >= MaxJSONEntries {
			return nil, fmt.Errorf("more than %d entries", MaxJSONEntries)
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, expectDelim(dec, ']')
}

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf("want %q, got %v", want, tok)
	}
	return nil
}

// decodeField decodes the array under key in a JSON object, skipping the
// other members.
func decodeField[T any](r io.Reader, key string) ([]T, error) {
	dec := json.NewDecoder(r)
	if err := expectDelim(dec, '{'); err != nil {
		return nil, err
	}
	var out []T
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if k, _ := tok.(string); k == key {
			if out, err = decodeArray[T](dec); err != nil {
				return nil, err
			}
			continue
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return out, expectDelim(dec, '}')
}
