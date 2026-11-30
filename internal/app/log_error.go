package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"syscall"

	"modernc.org/sqlite"
)

// upstreamStatus keeps the explanation for Settings and the trusted HTTP
// status for logs. Providers can put credentials in a reason phrase or body.
type upstreamStatus struct {
	status int
	err    error
}

func (e upstreamStatus) Error() string { return e.err.Error() }

// logError describes errors using known types and codes. Arbitrary Error
// strings can contain submitted values, upstream response data and URLs.
func logError(err error) string {
	var status upstreamStatus
	var dbErr *sqlite.Error
	var syntax *json.SyntaxError
	var mismatch *json.UnmarshalTypeError
	var oversized *http.MaxBytesError
	var dns *net.DNSError
	var network net.Error
	var transient transientError
	switch {
	case errors.As(err, &status):
		return fmt.Sprintf("upstream HTTP status %d", status.status)
	case errors.Is(err, errReconnect):
		return "Google withdrew access; reconnect in Settings"
	case errors.Is(err, errImmichRefused):
		return "Immich refused the credentials or permissions"
	case errors.Is(err, errSyncCredentials):
		return "could not decrypt credentials; check APP_ENCRYPTION_KEY"
	case errors.Is(err, errSyncPanic):
		return "sync panicked"
	case errors.Is(err, errJobPanic):
		return "job panicked"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "operation cancelled"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection reset"
	case errors.As(err, &dns):
		return "DNS lookup failed"
	case errors.As(err, &network) && network.Timeout():
		return "network timeout"
	case errors.As(err, &network):
		return "network request failed"
	case errors.As(err, &dbErr):
		return fmt.Sprintf("SQLite error %d", dbErr.Code())
	case errors.Is(err, sql.ErrNoRows):
		return "database row not found"
	case errors.Is(err, sql.ErrConnDone):
		return "database connection closed"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return "file not found"
	case errors.Is(err, syscall.ENOSPC):
		return "disk full"
	case errors.As(err, &oversized):
		return "body exceeded size limit"
	case errors.As(err, &syntax), errors.As(err, &mismatch):
		return "invalid JSON"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected end of response"
	case errors.As(err, &transient):
		return "temporary upstream failure"
	default:
		return fmt.Sprintf("operation failed (%T)", err)
	}
}
