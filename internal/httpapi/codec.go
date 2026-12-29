package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

const maxJSONBody = 1024 * 1024

func decodeObject(request *http.Request, allowAdditional bool, allowed ...string) (map[string]json.RawMessage, error) {
	body, err := io.ReadAll(io.LimitReader(request.Body, maxJSONBody+1))
	if err != nil || len(body) > maxJSONBody || !utf8.Valid(body) || !validSurrogates(body) {
		return nil, domain.ErrValidation
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, domain.ErrValidation
	}
	fields := make(map[string]json.RawMessage)
	seen := make(map[string]bool)
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return nil, domain.ErrValidation
		}
		name, ok := token.(string)
		if !ok {
			return nil, domain.ErrValidation
		}
		known := false
		for _, candidate := range allowed {
			if name == candidate {
				known = true
				break
			}
		}
		if !known && !allowAdditional {
			return nil, domain.ErrValidation
		}
		if seen[name] {
			return nil, domain.ErrValidation
		}
		seen[name] = true
		var value json.RawMessage
		if err = decoder.Decode(&value); err != nil || (known && bytes.Equal(bytes.TrimSpace(value), []byte("null"))) {
			return nil, domain.ErrValidation
		}
		if known {
			fields[name] = value
		}
	}
	if _, err = decoder.Token(); err != nil {
		return nil, domain.ErrValidation
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, domain.ErrValidation
	}
	return fields, nil
}

func validSurrogates(content []byte) bool {
	inString := false
	for index := 0; index < len(content); index++ {
		if content[index] == '"' {
			inString = !inString
			continue
		}
		if !inString || content[index] != '\\' {
			continue
		}
		index++
		if index >= len(content) || content[index] != 'u' {
			continue
		}
		if index+4 >= len(content) {
			return false
		}
		value, err := strconv.ParseUint(string(content[index+1:index+5]), 16, 16)
		if err != nil {
			return false
		}
		index += 4
		if value >= 0xdc00 && value <= 0xdfff {
			return false
		}
		if value >= 0xd800 && value <= 0xdbff {
			if index+6 >= len(content) || content[index+1] != '\\' || content[index+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(content[index+3:index+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			index += 6
		}
	}
	return true
}

func requireContentType(expected string, next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		values := request.Header.Values("Content-Type")
		if len(values) != 1 {
			http.Error(writer, http.StatusText(http.StatusUnsupportedMediaType), http.StatusUnsupportedMediaType)
			return
		}
		mediaType, _, err := mime.ParseMediaType(values[0])
		if err != nil || mediaType != expected {
			http.Error(writer, http.StatusText(http.StatusUnsupportedMediaType), http.StatusUnsupportedMediaType)
			return
		}
		next(writer, request)
	}
}

func field[T any](fields map[string]json.RawMessage, name string, required bool) (T, bool, error) {
	var result T
	data, present := fields[name]
	if !present {
		if required {
			return result, false, domain.ErrValidation
		}
		return result, false, nil
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, true, domain.ErrValidation
	}
	return result, true, nil
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func queryValue(request *http.Request, name string, required bool) (string, bool, error) {
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return "", false, domain.ErrValidation
	}
	values, present := query[name]
	if !present {
		if required {
			return "", false, domain.ErrValidation
		}
		return "", false, nil
	}
	if len(values) != 1 || values[0] == "" {
		return "", true, domain.ErrValidation
	}
	return values[0], true, nil
}
