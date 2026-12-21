// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package contracttests_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cratis/arc.go/concepts"
)

// Adapted from Arc.Kotlin 23c93a3's selected Arc 22.14.0 contract. Expectations
// are independent literals, never generated with the Arc result constructors.
func exerciseTaskBoard(t *testing.T, origin string) {
	t.Helper()
	if err := validateOrigin(origin); err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: nil, ResponseHeaderTimeout: 3 * time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	board := taskBoardContract{origin: origin, client: client, tasks: []map[string]any{}}
	cases := []taskBoardContractCase{
		{"initial-empty-query", func(t *testing.T) { board.assertTaskBoardSnapshot(t, "GET") }},
		{"typed-command-response", board.createTasks},
		{"get-query-arguments", board.getByID},
		{"structured-query-arguments", board.queryByID},
		{"enumerable-query-envelope", func(t *testing.T) { board.assertTaskBoardSnapshot(t, "QUERY") }},
		{"validate-without-side-effects", board.validateCreate},
		{"command-response-and-persisted-state", board.completeFirstTask},
		{"malformed-input-no-side-effects", board.rejectMalformedCreate},
		{"unknown-route-status", board.checkUnknownRoute},
	}
	if len(cases) != 9 {
		t.Fatalf("contract requires nine cases, got %d", len(cases))
	}
	executed := 0
	for _, tc := range cases {
		if !t.Run(tc.name, func(t *testing.T) { executed++; tc.run(t) }) {
			t.FailNow()
		}
	}
	if executed != 9 {
		t.Fatalf("vacuous conformance run: executed %d of 9 cases (check -run filter)", executed)
	}
}

func assertJSON(t *testing.T, got, want any) {
	t.Helper()
	body, normalized := normalizeTaskBoardJSON(t, want)
	actual, decoded := normalizeTaskBoardJSON(t, got)
	if !reflect.DeepEqual(decoded, normalized) {
		t.Fatalf("JSON = %s, want %s", actual, body)
	}
}

func validateOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil {
		return err
	}
	switch {
	case u.Scheme != "http",
		u.Hostname() != "127.0.0.1",
		u.Port() == "",
		u.User != nil,
		u.Path != "",
		u.RawQuery != "",
		u.Fragment != "":
		return fmt.Errorf("conformance host must be an explicit loopback HTTP origin: %q", origin)
	}
	return nil
}

const taskBoardCorrelation = "00112233-4455-4677-8899-aabbccddeeff"

type taskBoardContractCase struct {
	name string
	run  func(*testing.T)
}

type taskBoardContract struct {
	origin string
	client *http.Client
	tasks  []map[string]any
}

type taskBoardRequest struct {
	method  string
	path    string
	payload string
}

func (board *taskBoardContract) sendTaskBoardRequest(t *testing.T, request taskBoardRequest) (int, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, request.method, board.origin+request.path, strings.NewReader(request.payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Correlation-ID", taskBoardCorrelation)
	response, err := board.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(io.LimitReader(response.Body, 1_000_001))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read/close: %v / %v", readErr, closeErr)
	}
	if len(body) > 1_000_000 {
		t.Fatal("oversized conformance response")
	}
	t.Logf("%s %s request=%q status=%d headers=%v body=%s", request.method, request.path, request.payload, response.StatusCode, response.Header, body)
	decoded := decodeTaskBoardResponse(t, response, body)
	if request.method == "QUERY" && response.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("QUERY must be no-store")
	}
	return response.StatusCode, decoded
}

func (board *taskBoardContract) success(t *testing.T, request taskBoardRequest) map[string]any {
	t.Helper()
	status, body := board.sendTaskBoardRequest(t, request)
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	assertTaskBoardSuccessFields(t, body)
	assertTaskBoardMethodFields(t, request.method, body)
	return body
}

func (board *taskBoardContract) assertTaskBoardSnapshot(t *testing.T, method string) {
	t.Helper()
	payload := ""
	if method == "QUERY" {
		payload = `{"arguments":{}}`
	}
	body := board.success(t, taskBoardRequest{method: method, path: "/api/tasks", payload: payload})
	rows, ok := body["data"].([]any)
	if !ok {
		t.Fatalf("data must be an array, got %#v", body["data"])
	}
	actual := make([]map[string]any, len(rows))
	for index, row := range rows {
		actual[index] = taskBoardObjectRow(t, row)
	}
	sort.Slice(actual, func(i, j int) bool { return actual[i]["id"].(string) < actual[j]["id"].(string) })
	want := append([]map[string]any{}, board.tasks...)
	sort.Slice(want, func(i, j int) bool { return want[i]["id"].(string) < want[j]["id"].(string) })
	assertJSON(t, actual, want)
}

func (board *taskBoardContract) createTasks(t *testing.T) {
	t.Helper()
	for _, title := range []string{"HTTP parity task", "Distinct second task"} {
		body := board.success(t, taskBoardRequest{method: "POST", path: "/api/create-task", payload: fmt.Sprintf(`{"title":%q}`, title)})
		id := assertCreatedTaskResponse(t, body, title)
		board.tasks = append(board.tasks, map[string]any{"id": id, "title": title, "completed": false})
	}
	if board.tasks[0]["id"] == board.tasks[1]["id"] {
		t.Fatal("creates reused an identity")
	}
}

func decodeTaskBoardResponse(t *testing.T, response *http.Response, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if response.StatusCode != http.StatusNotFound {
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatalf("response JSON: %v", err)
		}
		if got := response.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
			t.Fatalf("content type = %q", got)
		}
		if got := response.Header.Get("X-Correlation-ID"); got != taskBoardCorrelation || decoded["correlationId"] != got {
			t.Fatalf("correlation header/body mismatch: %q / %v", got, decoded["correlationId"])
		}
	}
	return decoded
}

func assertCreatedTaskResponse(t *testing.T, body map[string]any, title string) string {
	t.Helper()
	response, ok := body["response"].(map[string]any)
	if !ok {
		t.Fatal("missing typed command response")
	}
	id, ok := response["id"].(string)
	if !ok {
		t.Fatal("response ID is not a string")
	}
	uuid, err := concepts.ParseUUID(id)
	switch {
	case err != nil,
		uuid.IsZero(),
		uuid.String() != id:
		t.Fatalf("invalid canonical UUID: %q", id)
	}
	assertJSON(t, response, map[string]any{"id": id, "title": title})
	return id
}

func taskBoardObjectRow(t *testing.T, row any) map[string]any {
	t.Helper()
	object, ok := row.(map[string]any)
	if !ok {
		t.Fatalf("row is not an object: %#v", row)
	}
	if _, ok := object["id"].(string); !ok {
		t.Fatal("row ID is not a string")
	}
	return object
}

func (board *taskBoardContract) getByID(t *testing.T) {
	t.Helper()
	for _, task := range board.tasks {
		body := board.success(t, taskBoardRequest{method: "GET", path: "/api/tasks/by-id?id=" + url.QueryEscape(task["id"].(string))})
		assertJSON(t, body["data"], task)
	}
}

func (board *taskBoardContract) queryByID(t *testing.T) {
	t.Helper()
	for index := len(board.tasks) - 1; index >= 0; index-- {
		task := board.tasks[index]
		body := board.success(t, taskBoardRequest{method: "QUERY", path: "/api/tasks/by-id", payload: fmt.Sprintf(`{"arguments":{"id":%q}}`, task["id"])})
		assertJSON(t, body["data"], task)
	}
}

func (board *taskBoardContract) validateCreate(t *testing.T) {
	t.Helper()
	body := board.success(t, taskBoardRequest{method: "POST", path: "/api/create-task/validate", payload: `{"title":"Validation does not execute"}`})
	if _, present := body["response"]; present {
		t.Fatal("validate must omit response")
	}
	board.assertTaskBoardSnapshot(t, "GET")
}

func (board *taskBoardContract) completeFirstTask(t *testing.T) {
	t.Helper()
	board.tasks[0]["completed"] = true
	body := board.success(t, taskBoardRequest{method: "POST", path: "/api/complete-task", payload: fmt.Sprintf(`{"taskId":%q}`, board.tasks[0]["id"])})
	assertJSON(t, body["response"], board.tasks[0])
	board.assertTaskBoardSnapshot(t, "GET")
}

func (board *taskBoardContract) rejectMalformedCreate(t *testing.T) {
	t.Helper()
	status, body := board.sendTaskBoardRequest(t, taskBoardRequest{method: "POST", path: "/api/create-task", payload: `{"title":`})
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", status)
	}
	assertJSON(t, body, map[string]any{
		"correlationId": taskBoardCorrelation, "isSuccess": false, "isAuthorized": true, "isValid": false, "hasExceptions": false,
		"validationResults": []any{map[string]any{"severity": 3, "message": "The request body could not be read or is not valid for this command.", "members": []any{}, "reason": "malformedRequest"}},
		"exceptionMessages": []any{}, "exceptionStackTrace": "", "authorizationFailureReason": "",
	})
	board.assertTaskBoardSnapshot(t, "GET")
}

func (board *taskBoardContract) checkUnknownRoute(t *testing.T) {
	t.Helper()
	status, _ := board.sendTaskBoardRequest(t, taskBoardRequest{method: "GET", path: "/api/nonexistent-conformance-route"})
	if status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", status)
	}
}

func assertTaskBoardSuccessFields(t *testing.T, body map[string]any) {
	t.Helper()
	for name, want := range map[string]any{"isSuccess": true, "isAuthorized": true, "isValid": true, "hasExceptions": false, "validationResults": []any{}, "exceptionMessages": []any{}, "exceptionStackTrace": ""} {
		if !reflect.DeepEqual(body[name], want) {
			t.Fatalf("%s = %#v, want %#v", name, body[name], want)
		}
	}
}

func assertTaskBoardMethodFields(t *testing.T, method string, body map[string]any) {
	t.Helper()
	if method == "POST" {
		if body["authorizationFailureReason"] != "" {
			t.Fatal("successful command must have empty authorizationFailureReason")
		}
		return
	}
	if body["isReady"] != true {
		t.Fatal("snapshot is not ready")
	}
	assertJSON(t, body["paging"], map[string]any{"page": 0, "size": 0, "totalItems": 0, "totalPages": 0})
}

func normalizeTaskBoardJSON(t *testing.T, value any) ([]byte, any) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var normalized any
	if err := json.Unmarshal(body, &normalized); err != nil {
		t.Fatal(err)
	}
	return body, normalized
}
