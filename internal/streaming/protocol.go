// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package streaming

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode"
)

// Message is the hub wire envelope. Absent optional fields are omitted, not null.
type Message struct {
	Type                           string    `json:"type"`
	QueryID                        string    `json:"queryId,omitempty"`
	Revision                       *Revision `json:"revision,omitempty"`
	Payload                        any       `json:"payload,omitempty"`
	Timestamp                      *int64    `json:"timestamp,omitempty"`
	KeepAliveIntervalMs            int64     `json:"keepAliveIntervalMs,omitempty"`
	SupportsSubscriptionRevisions  bool      `json:"supportsSubscriptionRevisions,omitempty"`
	SupportsSingleRequestSubscribe bool      `json:"supportsSingleRequestSubscribe,omitempty"`
}

// SubscriptionRequest is distinct from the QUERY JSON body. Arguments are text
// or explicit null; paging and sorting controls are flat.
type SubscriptionRequest struct {
	QueryName     string             `json:"queryName"`
	Arguments     map[string]*string `json:"arguments"`
	Page          *int32             `json:"page"`
	PageSize      *int32             `json:"pageSize"`
	SortBy        *string            `json:"sortBy"`
	SortDirection *string            `json:"sortDirection"`
	TransferMode  *string            `json:"transferMode"`
}

// SSEControl is the SSE POST envelope; WebSocket uses payload, not request.
type SSEControl struct {
	ConnectionID string               `json:"connectionId"`
	QueryID      string               `json:"queryId"`
	Revision     *Revision            `json:"revision"`
	Request      *SubscriptionRequest `json:"request"`
}

// ParseSSEControl accepts exactly one JSON object. Duplicate case-insensitive
// keys and excessive nesting fail closed rather than overriding revision/owner
// fields. Unknown fields remain permissive like the reference JSON contract.
func ParseSSEControl(body []byte, subscribe bool) (SSEControl, error) {
	if err := uniqueJSON(body); err != nil {
		return SSEControl{}, err
	}
	control, err := decodeSSEControl(body, subscribe)
	if err != nil {
		return SSEControl{}, ErrControl
	}
	if !validControlID(control.ConnectionID) || !validControlID(control.QueryID) {
		return SSEControl{}, ErrControl
	}
	if subscribe && !validSubscriptionRequest(control.Request) {
		return SSEControl{}, ErrControl
	}
	return control, nil
}

func decodeSSEControl(body []byte, subscribe bool) (SSEControl, error) {
	if subscribe {
		var control SSEControl
		err := json.Unmarshal(body, &control)
		return control, err
	}
	// request is not part of the unsubscribe DTO; treat it like any other
	// unknown field instead of applying subscribe-specific value constraints.
	var unsubscribe struct {
		ConnectionID string    `json:"connectionId"`
		QueryID      string    `json:"queryId"`
		Revision     *Revision `json:"revision"`
	}
	if err := json.Unmarshal(body, &unsubscribe); err != nil {
		return SSEControl{}, err
	}
	return SSEControl{ConnectionID: unsubscribe.ConnectionID, QueryID: unsubscribe.QueryID, Revision: unsubscribe.Revision}, nil
}

// ParseInitialSSESubscription reads the subscribe envelope of a hub GET. The
// connection is owned by the GET; a supplied connectionId is not a control field.
func ParseInitialSSESubscription(body []byte) (SSEControl, error) {
	if err := uniqueJSON(body); err != nil {
		return SSEControl{}, err
	}
	var initial struct {
		QueryID  string               `json:"queryId"`
		Revision *Revision            `json:"revision"`
		Request  *SubscriptionRequest `json:"request"`
	}
	if err := json.Unmarshal(body, &initial); err != nil {
		return SSEControl{}, ErrControl
	}
	control := SSEControl{QueryID: initial.QueryID, Revision: initial.Revision, Request: initial.Request}
	if !validControlID(control.QueryID) || !validSubscriptionRequest(control.Request) {
		return SSEControl{}, ErrControl
	}
	return control, nil
}

func validControlID(id string) bool { return id != "" && len(id) <= 256 }

func validSubscriptionRequest(request *SubscriptionRequest) bool {
	if request == nil || request.QueryName == "" {
		return false
	}
	if len(request.QueryName) > 1024 || len(request.Arguments) > 128 {
		return false
	}
	for name := range request.Arguments {
		if name == "" {
			return false
		}
	}
	return true
}

// WSControl uses payload for subscribe, unlike the SSE request envelope.
// Absent Ping timestamps are filled by the transport clock.
type WSControl struct {
	Type      string
	QueryID   string
	Revision  *Revision
	Request   *SubscriptionRequest
	Timestamp *int64
}

// ParseWSControl accepts bounded, unique-member JSON controls. Socket identity
// is fixed by the handshake; client-supplied connection/identity fields are not
// used to authorize subscriptions.
func ParseWSControl(body []byte, hub bool) (WSControl, error) {
	if err := uniqueJSON(body); err != nil {
		return WSControl{}, err
	}
	var envelope struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return WSControl{}, ErrControl
	}
	switch {
	case strings.EqualFold(envelope.Type, "Ping"), strings.EqualFold(envelope.Type, "Pong"):
		return parseWSHeartbeat(body, envelope.Type)
	case hub && strings.EqualFold(envelope.Type, "Subscribe"):
		return parseWSSubscribe(body)
	case hub && strings.EqualFold(envelope.Type, "Unsubscribe"):
		return parseWSUnsubscribe(body)
	default:
		return WSControl{}, ErrControl
	}
}

func parseWSHeartbeat(body []byte, messageType string) (WSControl, error) {
	var ping struct {
		Timestamp *int64 `json:"timestamp"`
	}
	if err := json.Unmarshal(body, &ping); err != nil {
		return WSControl{}, ErrControl
	}
	kind := "Ping"
	if strings.EqualFold(messageType, "Pong") {
		kind = "Pong"
	}
	return WSControl{Type: kind, Timestamp: ping.Timestamp}, nil
}

func parseWSSubscribe(body []byte) (WSControl, error) {
	var subscribe struct {
		QueryID  string               `json:"queryId"`
		Revision *Revision            `json:"revision"`
		Payload  *SubscriptionRequest `json:"payload"`
	}
	if err := json.Unmarshal(body, &subscribe); err != nil {
		return WSControl{}, ErrControl
	}
	request := subscribe.Payload
	if !validControlID(subscribe.QueryID) || !validSubscriptionRequest(request) {
		return WSControl{}, ErrControl
	}
	return WSControl{Type: "Subscribe", QueryID: subscribe.QueryID, Revision: subscribe.Revision, Request: request}, nil
}

func parseWSUnsubscribe(body []byte) (WSControl, error) {
	target, err := ParseSubscriptionTarget(body)
	if err != nil {
		return WSControl{}, err
	}
	return WSControl{Type: "Unsubscribe", QueryID: target.QueryID, Revision: target.Revision}, nil
}

// ParseSubscriptionTarget decodes only the query ID and revision of a control
// whose envelope has already been checked for ambiguous members.
func ParseSubscriptionTarget(body []byte) (SSEControl, error) {
	var target struct {
		QueryID  string    `json:"queryId"`
		Revision *Revision `json:"revision"`
	}
	if json.Unmarshal(body, &target) != nil || !validControlID(target.QueryID) {
		return SSEControl{}, ErrControl
	}
	return SSEControl{QueryID: target.QueryID, Revision: target.Revision}, nil
}

func uniqueJSON(body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return ErrControl
	}
	if err := jsonMembers(decoder, '{', 1); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ErrControl
	}
	return nil
}

// JSON's case-insensitive member matching uses Unicode simple folding, not
// lowercase alone (for example ASCII s and long s). Canonicalize the whole fold
// class so alternate spellings cannot override owner/revision fields.
func foldedJSONName(name string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < least {
				least = next
			}
		}
		return least
	}, name)
}

func jsonMembers(decoder *json.Decoder, opening json.Delim, depth int) error {
	if depth > 32 {
		return ErrControl
	}
	seen := map[string]bool{}
	for decoder.More() {
		if opening == '{' && !recordJSONMemberName(decoder, seen) {
			return ErrControl
		}
		if err := jsonMemberValue(decoder, depth); err != nil {
			return err
		}
	}
	return jsonContainerEnd(decoder, opening)
}

func recordJSONMemberName(decoder *json.Decoder, seen map[string]bool) bool {
	token, err := decoder.Token()
	name, ok := token.(string)
	if err != nil || !ok {
		return false
	}
	folded := foldedJSONName(name)
	if seen[folded] {
		return false
	}
	seen[folded] = true
	return true
}

func jsonMemberValue(decoder *json.Decoder, depth int) error {
	token, err := decoder.Token()
	if err != nil {
		return ErrControl
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	if delim != '{' && delim != '[' {
		return ErrControl
	}
	return jsonMembers(decoder, delim, depth+1)
}

func jsonContainerEnd(decoder *json.Decoder, opening json.Delim) error {
	end, err := decoder.Token()
	if err != nil {
		return ErrControl
	}
	if opening == '{' && end != json.Delim('}') {
		return ErrControl
	}
	if opening == '[' && end != json.Delim(']') {
		return ErrControl
	}
	return nil
}

// SubscribeRouting is what an SSE subscribe control must reveal before the host may act on it: which
// connection and subscription it addresses and which query it names. It never decodes arguments.
type SubscribeRouting struct {
	ConnectionID string
	QueryID      string
	QueryName    string
}

// shallowObject decodes one JSON object's members without descending into their values and fails
// on duplicate case-insensitive keys. Argument values are left to the strict parser, which runs after
// caller-identity keys have been stripped from them.
func shallowObject(raw []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if first, err := decoder.Token(); err != nil || first != json.Delim('{') {
		return nil, ErrControl
	}
	members := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, ErrControl
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, ErrControl
		}
		folded := foldedJSONName(key)
		if _, seen := members[folded]; seen {
			return nil, ErrControl
		}
		members[folded] = value
	}
	if last, err := decoder.Token(); err != nil || last != json.Delim('}') {
		return nil, ErrControl
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrControl
	}
	return members, nil
}

// RejectAmbiguousEnvelope fails a control body whose top level, or whose envelope object, repeats a
// key case-insensitively. The strict parsers reject the same bodies, so a caller-identity peek that
// runs this first never routes on a key the strict decode would refuse.
func RejectAmbiguousEnvelope(body []byte, envelope string) error {
	members, err := shallowObject(body)
	if err != nil {
		return err
	}
	if value, ok := members[foldedJSONName(envelope)]; ok && len(value) > 0 && value[0] == '{' {
		_, err = shallowObject(value)
	}
	return err
}

// PeekSubscribeRouting is the one routing parser for SSE subscribe controls. It rejects ambiguous
// envelopes first, then reads only the routing fields with the same case-insensitive matching the
// strict decode uses, so both always name the same query. It never decodes argument values.
func PeekSubscribeRouting(body []byte) (SubscribeRouting, error) {
	if err := RejectAmbiguousEnvelope(body, "request"); err != nil {
		return SubscribeRouting{}, err
	}
	var peek struct {
		ConnectionID string `json:"connectionId"`
		QueryID      string `json:"queryId"`
		Request      *struct {
			QueryName string `json:"queryName"`
		} `json:"request"`
	}
	if json.Unmarshal(body, &peek) != nil {
		return SubscribeRouting{}, ErrControl
	}
	routing := SubscribeRouting{ConnectionID: peek.ConnectionID, QueryID: peek.QueryID}
	if peek.Request != nil {
		routing.QueryName = peek.Request.QueryName
	}
	return routing, nil
}
