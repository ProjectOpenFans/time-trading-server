package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"strconv"
	"unicode/utf8"
)

func parsePositiveID(value string) (int64, bool) {
	id, err := strconv.ParseUint(value, 10, 63)
	return int64(id), err == nil && id > 0
}

func parseListLimit(value string, max int) (int, bool) {
	size, err := strconv.ParseUint(value, 10, 8)
	return int(size), err == nil && size > 0 && int(size) <= max
}

const listCursorSize = 16

var listCursorEncoding = base64.RawURLEncoding.Strict()

func decodeCursor(value string) (createdAt, id int64, valid bool) {
	if len(value) != listCursorEncoding.EncodedLen(listCursorSize) {
		return 0, 0, false
	}
	data, err := listCursorEncoding.DecodeString(value)
	if err != nil || len(data) != listCursorSize {
		return 0, 0, false
	}
	id = int64(binary.BigEndian.Uint64(data[8:]))
	return int64(binary.BigEndian.Uint64(data[:8])), id, id > 0
}

func encodeCursor(createdAt, id int64) *string {
	var data [listCursorSize]byte
	binary.BigEndian.PutUint64(data[:8], uint64(createdAt))
	binary.BigEndian.PutUint64(data[8:], uint64(id))
	value := listCursorEncoding.EncodeToString(data[:])
	return &value
}

func decodeJSONBody(body io.Reader, dst any) bool {
	raw, err := io.ReadAll(body)
	if err != nil || !utf8.Valid(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return false
	}
	return decoder.Decode(&struct{}{}) == io.EOF
}
