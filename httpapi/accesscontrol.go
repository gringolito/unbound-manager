package httpapi

import (
	"encoding/json/jsontext"
	"net/http"

	"github.com/gringolito/unbound-manager/conf"
)

const accessControlPath = basePath + "/access-control-rules"

type accessControlRule struct {
	Network string `json:"network"`
	Action  string `json:"action"`
}

func toAccessControlRule(rule conf.AccessControlRule) accessControlRule {
	return accessControlRule{Network: rule.Network.String(), Action: rule.Action.String()}
}

func (h *handler) listAccessControlRules(http.ResponseWriter, *http.Request) (response, error) {
	rules, err := h.settings.AccessControlRules()
	if err != nil {
		return response{}, err
	}

	body := make([]accessControlRule, len(rules))
	for i, rule := range rules {
		body[i] = toAccessControlRule(rule)
	}

	return response{status: http.StatusOK, body: body}, nil
}

func (h *handler) readAccessControlRule(_ http.ResponseWriter, r *http.Request) (response, error) {
	var invalid invalidInput

	network := invalid.pathNetwork(r)
	if invalid != nil {
		return response{}, invalid
	}

	rule, err := h.settings.FindAccessControlRule(network)
	if err != nil {
		return response{entry: network.String()}, err
	}

	return response{status: http.StatusOK, body: toAccessControlRule(rule), entry: network.String()}, nil
}

func (h *handler) createAccessControlRule(w http.ResponseWriter, r *http.Request) (response, error) {
	var (
		rule    conf.AccessControlRule
		invalid invalidInput
	)

	fields := invalid.object(w, r, "network", "action")
	if fields != nil {
		rule.Network = invalid.network(fields["network"])
		rule.Action = invalid.action(fields["action"])
	}

	if invalid != nil {
		return response{}, invalid
	}

	entry := rule.Network.String()
	if err := h.settings.CreateAccessControlRule(r.Context(), rule); err != nil {
		return response{entry: entry}, err
	}

	return response{
		status:   http.StatusCreated,
		location: accessControlPath + "/" + entry,
		body:     toAccessControlRule(rule),
		entry:    entry,
	}, nil
}

func (h *handler) updateAccessControlRule(w http.ResponseWriter, r *http.Request) (response, error) {
	var (
		rule    conf.AccessControlRule
		invalid invalidInput
	)

	rule.Network = invalid.pathNetwork(r)

	fields := invalid.object(w, r, "action")
	if fields != nil {
		rule.Action = invalid.action(fields["action"])
	}

	if invalid != nil {
		return response{}, invalid
	}

	if err := h.settings.UpdateAccessControlRule(r.Context(), rule); err != nil {
		return response{entry: rule.Network.String()}, err
	}

	return response{status: http.StatusOK, body: toAccessControlRule(rule), entry: rule.Network.String()}, nil
}

func (h *handler) deleteAccessControlRule(_ http.ResponseWriter, r *http.Request) (response, error) {
	var invalid invalidInput

	network := invalid.pathNetwork(r)
	if invalid != nil {
		return response{}, invalid
	}

	if err := h.settings.DeleteAccessControlRule(r.Context(), network); err != nil {
		return response{entry: network.String()}, err
	}

	return response{status: http.StatusNoContent, entry: network.String()}, nil
}

// pathNetwork reads the network that a path splits into its address and prefix length.
func (in *invalidInput) pathNetwork(r *http.Request) conf.Network {
	// Stands in for a bad address, so that the prefix length is still checked.
	host := "::"

	address, err := conf.ParseAddress(r.PathValue("address"))
	if err != nil {
		in.add("address", "Not an IP address.")
	} else {
		host = address.String()
	}

	network, err := conf.ParseNetwork(host + "/" + r.PathValue("prefixLength"))
	if err != nil {
		in.add("prefixLength", "Not a prefix length for the address.")
	}

	return network
}

func (in *invalidInput) network(value jsontext.Value) conf.Network {
	if s, ok := jsonString(value); ok {
		if network, err := conf.ParseNetwork(s); err == nil {
			return network
		}
	}

	in.add("/network", "Required, as an IP network or address.")

	return conf.Network{}
}

func (in *invalidInput) action(value jsontext.Value) conf.Action {
	if s, ok := jsonString(value); ok {
		if action, err := conf.ParseAction(s); err == nil {
			return action
		}
	}

	in.add("/action", "Required, as an access control action.")

	return conf.Action{}
}
