package httpapi

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
)

const maxBodyBytes = 64 << 10

func (in *invalidInput) add(field, message string) {
	*in = append(*in, inputError{Field: field, Message: message})
}

// object reads a JSON object body and reports the fields that aren't in known. It returns nil when
// the body isn't an object.
func (in *invalidInput) object(w http.ResponseWriter, r *http.Request, known ...string) map[string]jsontext.Value {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		in.add("", "The body is too large or incomplete.")

		return nil
	}

	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		in.add("", "The body isn't a JSON object with distinct fields.")

		return nil
	}

	escape := strings.NewReplacer("~", "~0", "/", "~1", "\r", " ", "\n", " ")

	for _, field := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(known, field) {
			in.add("/"+escape.Replace(field), "Unknown field.")
		}
	}

	return fields
}

func jsonString(value jsontext.Value) (string, bool) {
	if value.Kind() != jsontext.KindString {
		return "", false
	}

	var s string

	return s, json.Unmarshal(value, &s) == nil
}
