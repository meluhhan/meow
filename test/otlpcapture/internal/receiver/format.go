package receiver

import (
	"fmt"
	"mime"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// format is an OTLP/HTTP wire format.
type format int

const (
	formatProtobuf format = iota + 1
	formatJSON
)

const (
	contentTypeProtobuf = "application/x-protobuf"
	contentTypeJSON     = "application/json"
)

// parseFormat returns the wire format named by a Content-Type header.
func parseFormat(contentType string) (format, error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return 0, fmt.Errorf("parse content type %q: %w", contentType, err)
	}
	switch mediaType {
	case contentTypeProtobuf:
		return formatProtobuf, nil
	case contentTypeJSON:
		return formatJSON, nil
	default:
		return 0, fmt.Errorf("unsupported content type %q", mediaType)
	}
}

// contentType returns the Content-Type header value for f.
func (f format) contentType() string {
	if f == formatJSON {
		return contentTypeJSON
	}
	return contentTypeProtobuf
}

// extension returns the fixture file extension for f.
func (f format) extension() string {
	if f == formatJSON {
		return "json"
	}
	return "pb"
}

// formatFromExtension is the inverse of extension.
func formatFromExtension(ext string) format {
	if ext == "json" {
		return formatJSON
	}
	return formatProtobuf
}

// unmarshal decodes data in format f into m. Unknown JSON fields are
// ignored, as the OTLP specification requires of receivers.
func (f format) unmarshal(data []byte, m proto.Message) error {
	if f == formatJSON {
		return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(data, m)
	}
	return proto.Unmarshal(data, m)
}

// marshal encodes m in format f.
func (f format) marshal(m proto.Message) ([]byte, error) {
	if f == formatJSON {
		return protojson.Marshal(m)
	}
	return proto.Marshal(m)
}
