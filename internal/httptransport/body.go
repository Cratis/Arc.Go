// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package httptransport implements bounded unary HTTP input and encoding.
package httptransport

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
)

// ReadBody enforces media/encoding policy and returns an HTTP override on failure.
func ReadBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, int, error) {
	if !supportsBodyRepresentation(r.Header) {
		return nil, 415, errors.New("unsupported request representation")
	}
	if r.Body == nil {
		return nil, 0, nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return body, 0, nil
	}
	var max *http.MaxBytesError
	if errors.As(err, &max) {
		return nil, 413, err
	}
	return nil, 400, err
}

func supportsBodyRepresentation(header http.Header) bool {
	contentType, encoding := bodyRepresentationHeaders(header)
	unsupported := len(contentType) > 1 || len(encoding) > 1
	if len(encoding) == 1 && !supportsBodyEncoding(encoding[0]) {
		unsupported = true
	}
	if len(contentType) == 1 && !supportsBodyMediaType(contentType[0]) {
		unsupported = true
	}
	return !unsupported
}

func bodyRepresentationHeaders(header http.Header) (contentType, encoding []string) {
	for name, values := range header {
		if strings.EqualFold(name, "Content-Type") {
			contentType = append(contentType, values...)
		}
		if strings.EqualFold(name, "Content-Encoding") {
			encoding = append(encoding, values...)
		}
	}
	return contentType, encoding
}

func supportsBodyEncoding(encoding string) bool {
	return encoding == "" || strings.EqualFold(encoding, "identity")
}

func supportsBodyMediaType(value string) bool {
	if value == "" {
		return true
	}
	media, parameters, err := mime.ParseMediaType(value)
	jsonMedia := media == "application/json" || strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")
	if err != nil || !jsonMedia {
		return false
	}
	charset := parameters["charset"]
	return charset == "" || strings.EqualFold(charset, "utf-8")
}
