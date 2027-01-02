package httpapi

import (
	"errors"
	"net/http"

	"github.com/gringolito/unbound-manager/unbound"
)

type problem struct {
	Status        int          `json:"status"`
	Title         string       `json:"title"`
	Detail        string       `json:"detail"`
	Code          string       `json:"code"`
	RequestID     string       `json:"requestId"`
	Errors        []inputError `json:"errors,omitzero"`
	Scope         string       `json:"scope,omitzero"`
	File          string       `json:"file,omitzero"`
	UnboundOutput []string     `json:"unboundOutput,omitzero"`
}

type inputError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// invalidInput is every problem found in a request.
type invalidInput []inputError

func (invalidInput) Error() string { return "invalid input" }

func problemFor(err error) problem {
	if invalid, ok := errors.AsType[invalidInput](err); ok {
		return problem{
			Status: http.StatusBadRequest,
			Code:   "invalid_input",
			Detail: "The request has invalid values.",
			Errors: invalid,
		}
	}

	if errors.Is(err, unbound.ErrNotFound) {
		return problem{Status: http.StatusNotFound, Code: "not_found", Detail: "The entry doesn't exist."}
	}

	if exists, ok := errors.AsType[*unbound.ExistsError](err); ok {
		return problem{
			Status: http.StatusConflict,
			Code:   "already_exists",
			Detail: "The entry is already declared.",
			File:   exists.File,
		}
	}

	if errors.Is(err, unbound.ErrNotStarted) {
		return problem{
			Status: http.StatusConflict,
			Code:   "conflicting_change",
			Detail: "Another change got in the way. Retry the request.",
		}
	}

	if rejected, ok := errors.AsType[*unbound.RejectedError](err); ok {
		return rejectedProblem(rejected)
	}

	if unreadable, ok := errors.AsType[*unbound.UnreadableError](err); ok {
		return problem{
			Status: http.StatusInternalServerError,
			Code:   "unreadable_configuration",
			Detail: "A configuration file can't be read.",
			File:   unreadable.File,
		}
	}

	return problem{
		Status: http.StatusInternalServerError,
		Code:   "internal_error",
		Detail: "The service failed to handle the request.",
	}
}

func rejectedProblem(rejected *unbound.RejectedError) problem {
	p := problem{
		Status:        http.StatusUnprocessableEntity,
		Code:          "change_rejected",
		Detail:        "Unbound rejected the change.",
		UnboundOutput: append([]string{}, rejected.Output...),
	}

	// The reason for an exit goes only to Unbound's log, which the service can't read.
	if rejected.Stopped {
		p.Detail = "Unbound stopped after the reload. The previous files are back."
	}

	return p
}
