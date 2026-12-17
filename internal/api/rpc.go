package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Driving a device has no REST route: it is JSON-RPC on /rpc, the transport mobilecli and the
// MCP server use. It is not part of public-api.json.
const rpcPath = "/rpc"

// errBadAnswer means something other than the API answered, such as a proxy.
var errBadAnswer = errors.New("the server sent an answer that makes no sense")

// errNoResult is an answer whose result is null. Most methods have to send one, but a device
// answers null for an empty list. A result that is missing altogether is a broken answer.
var errNoResult = fmt.Errorf("%w: a null result", errBadAnswer)

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

// call runs one JSON-RPC method. out may be nil.
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	response := rpcResponse{}
	request := rpcRequest{JSONRPC: "2.0", ID: 1, Method: method, Params: params}
	if err := c.do(ctx, http.MethodPost, rpcPath, nil, request, &response); err != nil {
		return err
	}
	if response.Error != nil {
		return response.Error.asError()
	}
	if response.JSONRPC != request.JSONRPC || response.ID != request.ID {
		return fmt.Errorf("%w: %s", errBadAnswer, method)
	}
	if out == nil {
		return nil
	}
	if len(response.Result) == 0 {
		return fmt.Errorf("%w: %s without a result", errBadAnswer, method)
	}
	if string(response.Result) == "null" {
		return fmt.Errorf("%w from %s", errNoResult, method)
	}
	if err := json.Unmarshal(response.Result, out); err != nil {
		return fmt.Errorf("decode the %s result: %w", method, err)
	}
	return nil
}

// asError gives an RPC failure the shape of a REST one. Most carry a generic message and
// put the cause in data.
func (e *rpcError) asError() *Error {
	message := e.Message
	if e.Data != "" && !strings.Contains(message, e.Data) {
		message = e.Data
	}
	if name, known := rpcCodeNames()[e.Code]; known {
		return &Error{Code: name, Message: message}
	}
	// The number is for whoever has to look it up. A script has nothing to match it with.
	return &Error{Code: "unknown_error", Message: fmt.Sprintf("%s (server code %d)", message, e.Code)}
}

// rpcCodeNames names the codes of mobilefleet-server/pkg/jsonrpc. A problem that the REST API
// has too goes by the name it has there.
func rpcCodeNames() map[int]string {
	return map[int]string{
		-32700: "invalid_body",
		-32600: "invalid_request",
		-32601: "method_not_found",
		-32602: "invalid_params",
		-32603: "internal_error",
		-32000: "server_error",
		-32001: "unauthorized",
		-32002: "token_expired",
		-32003: "forbidden",
		-32010: "device_not_found",
		-32011: "file_not_found",
		-32020: "device_not_allocated",
		-32021: "device_unavailable",
		-32022: "no_device_available",
		-32023: "concurrency_limit",
		-32024: "server_draining",
		-32025: "account_suspended",
		-32026: "insufficient_credits",
		-32027: "device_provisioning",
		-32028: "not_eligible",
		-32029: "incompatible_os_version",
		-32030: "too_many_connections",
		-32031: "file_too_large",
		-32032: "no_compatible_device",
		-32033: "billing_blocked",
		-32040: "invalid_filename",
		-32041: "invalid_filesize",
		-32042: "upload_failed",
		-32050: "device_timeout",
	}
}
