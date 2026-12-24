package acp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
)

// rpcRequest is a JSON-RPC 2.0 request.
type rpcRequest struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      int64       `json:"id"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params,omitempty"`
}

// rpcResponse is a JSON-RPC 2.0 response.
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError represents a JSON-RPC error.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if len(e.Data) > 0 {
		return fmt.Sprintf("rpc error %d: %s | data: %s", e.Code, e.Message, string(e.Data))
	}
	return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message)
}

// ErrTransportClosed reports that the ACP stream ended before a pending
// request received a response.
var ErrTransportClosed = errors.New("ACP transport closed")

// Transport handles ndjson JSON-RPC 2.0 over stdio pipes.
type Transport struct {
	writer  io.Writer
	scanner *bufio.Scanner
	nextID  atomic.Int64
	mu      sync.Mutex // protects writer

	pending   map[int64]chan *rpcResponse
	pendingMu sync.Mutex

	// done is closed exactly once when either the read loop or process watcher
	// owns transport shutdown. doneErr is immutable after done closes.
	done      chan struct{}
	doneErr   error
	closeOnce sync.Once

	// OnNotification is called for incoming notifications.
	OnNotification func(method string, params json.RawMessage)

	// OnRequest is called for server-initiated requests, such as tool permission
	// prompts. The returned value is sent as the JSON-RPC result.
	OnRequest func(method string, params json.RawMessage) interface{}
}

// NewTransport creates a transport over the given reader/writer (typically stdout/stdin of a child process).
// maxBuffer sets the maximum token size for the line scanner (bytes). If <= 0, defaults to 64 MiB.
func NewTransport(r io.Reader, w io.Writer, maxBuffer int) *Transport {
	if maxBuffer <= 0 {
		maxBuffer = 64 * 1024 * 1024
	}
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 1024*1024), maxBuffer)
	return &Transport{
		writer:  w,
		scanner: s,
		pending: make(map[int64]chan *rpcResponse),
		done:    make(chan struct{}),
	}
}

// Send sends a JSON-RPC request and blocks until the response arrives or ReadLoop exits.
func (t *Transport) Send(method string, params interface{}) (json.RawMessage, error) {
	// Fast path: if ReadLoop already dead, fail immediately.
	select {
	case <-t.done:
		if t.doneErr != nil {
			return nil, fmt.Errorf("transport closed: %w", t.doneErr)
		}
		return nil, fmt.Errorf("transport closed")
	default:
	}

	id := t.nextID.Add(1)
	ch := make(chan *rpcResponse, 1)

	data, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	t.pendingMu.Lock()
	t.pending[id] = ch
	t.pendingMu.Unlock()

	t.mu.Lock()
	_, err = t.writer.Write(data)
	t.mu.Unlock()
	if err != nil {
		t.pendingMu.Lock()
		delete(t.pending, id)
		t.pendingMu.Unlock()
		return nil, fmt.Errorf("write: %w", err)
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-t.done:
		t.pendingMu.Lock()
		delete(t.pending, id)
		t.pendingMu.Unlock()
		if t.doneErr != nil {
			return nil, fmt.Errorf("transport closed: %w", t.doneErr)
		}
		return nil, fmt.Errorf("transport closed")
	}
}

// SendNotification sends a JSON-RPC 2.0 notification (no id, no response awaited).
// Used for spec-compliant fire-and-forget methods such as session/cancel.
func (t *Transport) SendNotification(method string, params interface{}) error {
	select {
	case <-t.done:
		if t.doneErr != nil {
			return fmt.Errorf("transport closed: %w", t.doneErr)
		}
		return fmt.Errorf("transport closed")
	default:
	}
	data, err := json.Marshal(struct {
		JSONRPC string      `json:"jsonrpc"`
		Method  string      `json:"method"`
		Params  interface{} `json:"params,omitempty"`
	}{JSONRPC: "2.0", Method: method, Params: params})
	if err != nil {
		return err
	}
	data = append(data, '\n')
	t.mu.Lock()
	_, err = t.writer.Write(data)
	t.mu.Unlock()
	if err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

// ReadLoop reads ndjson lines and dispatches responses and notifications. Blocks until EOF.
func (t *Transport) ReadLoop() error {
	for t.scanner.Scan() {
		line := t.scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var peek struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(line, &peek) != nil {
			continue
		}

		switch {
		case peek.ID != nil && peek.Method == "":
			// Response to our request
			var resp rpcResponse
			if json.Unmarshal(line, &resp) != nil {
				continue
			}
			t.pendingMu.Lock()
			if ch, ok := t.pending[*resp.ID]; ok {
				delete(t.pending, *resp.ID)
				ch <- &resp
			}
			t.pendingMu.Unlock()

		case peek.Method != "" && peek.ID == nil:
			// Notification
			var notif struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &notif) != nil {
				continue
			}
			if t.OnNotification != nil {
				t.OnNotification(notif.Method, notif.Params)
			}

		case peek.ID != nil && peek.Method != "":
			// Server-initiated request (e.g. permission).
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) != nil {
				continue
			}
			result := defaultRequestResult(req.Method, req.Params)
			if t.OnRequest != nil {
				result = t.OnRequest(req.Method, req.Params)
			}
			t.respond(req.ID, result)
		}
	}

	scanErr := t.scanner.Err()
	reason := error(ErrTransportClosed)
	if scanErr != nil {
		reason = fmt.Errorf("%w: %v", ErrTransportClosed, scanErr)
	}
	if !t.closeWithError(reason) {
		return t.closeError()
	}
	return scanErr
}

// RequestError is serialized as a JSON-RPC error response for an agent-to-client
// request that the client cannot safely serve.
type RequestError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func defaultRequestResult(method string, params json.RawMessage) interface{} {
	if method == MethodRequestPermission {
		return DenyRequestResult(params)
	}
	return RequestError{Code: -32601, Message: "Method not found"}
}

// ApproveRequestResult is the ACP permission result used when a server-initiated
// permission request is allowed by local policy.
func ApproveRequestResult(params ...json.RawMessage) interface{} {
	return permissionResult(true, params...)
}

// DenyRequestResult is the ACP permission result used when a server-initiated
// permission request is blocked by local policy.
func DenyRequestResult(params ...json.RawMessage) interface{} {
	return permissionResult(false, params...)
}

func permissionResult(allow bool, params ...json.RawMessage) interface{} {
	if len(params) > 0 {
		if optionID := selectPermissionOption(params[0], allow); optionID != "" {
			return map[string]interface{}{
				"outcome": map[string]string{"outcome": "selected", "optionId": optionID},
			}
		}
	}
	return map[string]interface{}{
		"outcome": map[string]string{"outcome": "cancelled"},
	}
}

func selectPermissionOption(params json.RawMessage, allow bool) string {
	var req struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if json.Unmarshal(params, &req) != nil {
		return ""
	}
	preferred := []string{"reject_once", "reject_always", "deny_once", "deny_always"}
	if allow {
		preferred = []string{"allow_once", "allow_always"}
	}
	for _, want := range preferred {
		for _, opt := range req.Options {
			if opt.OptionID == want || opt.Kind == want {
				return opt.OptionID
			}
		}
	}
	for _, opt := range req.Options {
		if allow && strings.HasPrefix(opt.Kind, "allow") {
			return opt.OptionID
		}
		if !allow && (strings.HasPrefix(opt.Kind, "reject") || strings.HasPrefix(opt.Kind, "deny")) {
			return opt.OptionID
		}
	}
	return ""
}

// closeWithError closes the transport once and unblocks every pending Send.
// The first shutdown owner defines the cause observed by callers.
func (t *Transport) closeWithError(reason error) bool {
	closed := false
	t.closeOnce.Do(func() {
		t.doneErr = reason
		close(t.done)
		closed = true
	})
	return closed
}

func (t *Transport) closeError() error {
	select {
	case <-t.done:
		return t.doneErr
	default:
		return nil
	}
}

func (t *Transport) respond(id int64, result interface{}) {
	var data []byte
	var err error
	if rpcErr, ok := result.(RequestError); ok {
		data, err = json.Marshal(struct {
			JSONRPC string       `json:"jsonrpc"`
			ID      int64        `json:"id"`
			Error   RequestError `json:"error"`
		}{JSONRPC: "2.0", ID: id, Error: rpcErr})
	} else {
		data, err = json.Marshal(struct {
			JSONRPC string      `json:"jsonrpc"`
			ID      int64       `json:"id"`
			Result  interface{} `json:"result"`
		}{JSONRPC: "2.0", ID: id, Result: result})
	}
	if err != nil {
		return
	}
	data = append(data, '\n')
	t.mu.Lock()
	_, _ = t.writer.Write(data)
	t.mu.Unlock()
}
