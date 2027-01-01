package httpapi

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gringolito/unbound-manager/conf"
)

const maxBodyBytes = 64 << 10

type stubZone struct {
	Name      string   `json:"name"`
	Addresses []string `json:"addresses"`
}

func toStubZone(zone conf.StubZone) stubZone {
	addresses := make([]string, len(zone.Addresses))
	for i, address := range zone.Addresses {
		addresses[i] = address.String()
	}

	return stubZone{Name: zone.Name.String(), Addresses: addresses}
}

func (h *handler) listStubZones(http.ResponseWriter, *http.Request) (response, error) {
	zones, err := h.zones.StubZones()
	if err != nil {
		return response{}, err
	}

	body := make([]stubZone, len(zones))
	for i, zone := range zones {
		body[i] = toStubZone(zone)
	}

	return response{status: http.StatusOK, body: body}, nil
}

func (h *handler) readStubZone(_ http.ResponseWriter, r *http.Request) (response, error) {
	var invalid invalidInput

	name := invalid.pathName(r)
	if invalid != nil {
		return response{}, invalid
	}

	zone, err := h.zones.FindStubZone(name)
	if err != nil {
		return response{entry: name.String()}, err
	}

	return response{status: http.StatusOK, body: toStubZone(zone), entry: name.String()}, nil
}

func (h *handler) createStubZone(w http.ResponseWriter, r *http.Request) (response, error) {
	var (
		zone    conf.StubZone
		invalid invalidInput
	)

	fields := invalid.object(w, r, "name", "addresses")
	if fields != nil {
		zone.Name = invalid.name(fields["name"])
		zone.Addresses = invalid.addresses(fields["addresses"])
	}

	if invalid != nil {
		return response{entry: zone.Name.String()}, invalid
	}

	if err := h.zones.CreateStubZone(r.Context(), zone); err != nil {
		return response{entry: zone.Name.String()}, err
	}

	return response{
		status:   http.StatusCreated,
		location: basePath + "/stub-zones/" + zone.Name.String(),
		body:     toStubZone(zone),
		entry:    zone.Name.String(),
	}, nil
}

func (h *handler) updateStubZone(w http.ResponseWriter, r *http.Request) (response, error) {
	var (
		zone    conf.StubZone
		invalid invalidInput
	)

	zone.Name = invalid.pathName(r)

	fields := invalid.object(w, r, "addresses")
	if fields != nil {
		zone.Addresses = invalid.addresses(fields["addresses"])
	}

	if invalid != nil {
		return response{entry: zone.Name.String()}, invalid
	}

	if err := h.zones.UpdateStubZone(r.Context(), zone); err != nil {
		return response{entry: zone.Name.String()}, err
	}

	return response{status: http.StatusOK, body: toStubZone(zone), entry: zone.Name.String()}, nil
}

func (h *handler) deleteStubZone(_ http.ResponseWriter, r *http.Request) (response, error) {
	var invalid invalidInput

	name := invalid.pathName(r)
	if invalid != nil {
		return response{}, invalid
	}

	if err := h.zones.DeleteStubZone(r.Context(), name); err != nil {
		return response{entry: name.String()}, err
	}

	return response{status: http.StatusNoContent, entry: name.String()}, nil
}

func (in *invalidInput) add(field, message string) {
	*in = append(*in, inputError{Field: field, Message: message})
}

func (in *invalidInput) pathName(r *http.Request) conf.Name {
	name, err := conf.ParseName(r.PathValue("zoneName"))
	if err != nil {
		in.add("zoneName", "Not a domain name.")
	}

	return name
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

func (in *invalidInput) name(value jsontext.Value) conf.Name {
	if s, ok := jsonString(value); ok {
		if name, err := conf.ParseName(s); err == nil {
			return name
		}
	}

	in.add("/name", "Required, as a domain name.")

	return conf.Name{}
}

func (in *invalidInput) addresses(value jsontext.Value) []conf.Address {
	var items []jsontext.Value
	if value.Kind() != jsontext.KindBeginArray || json.Unmarshal(value, &items) != nil || len(items) == 0 {
		in.add("/addresses", "Required, as a list of at least one IP address.")

		return nil
	}

	addresses := make([]conf.Address, 0, len(items))
	seen := map[conf.Address]bool{}

	for i, item := range items {
		field := "/addresses/" + strconv.Itoa(i)
		s, ok := jsonString(item)

		address, err := conf.ParseAddress(s)

		switch {
		case !ok || err != nil:
			in.add(field, "Not an IP address.")
		case seen[address]:
			in.add(field, "Repeats an earlier address.")
		default:
			seen[address] = true
			addresses = append(addresses, address)
		}
	}

	return addresses
}
