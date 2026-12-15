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
	if len(response.Result) == 0 || string(response.Result) == "null" {
		return fmt.Errorf("%w: %s without a result", errBadAnswer, method)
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
	return &Error{Code: rpcCodeName(e.Code), Message: message}
}

// rpcCodeName names the codes of mobilefleet-server/pkg/jsonrpc a script may want to match.
func rpcCodeName(code int) string {
	switch code {
	case -32000:
		return "server_error"
	case -32601:
		return "method_not_found"
	case -32602:
		return "invalid_params"
	case -32003:
		return "forbidden"
	case -32010:
		return "device_not_found"
	case -32020:
		return "device_not_allocated"
	case -32021:
		return "device_unavailable"
	case -32027:
		return "device_provisioning"
	case -32050:
		return "device_timeout"
	default:
		return fmt.Sprintf("rpc_%d", code)
	}
}
