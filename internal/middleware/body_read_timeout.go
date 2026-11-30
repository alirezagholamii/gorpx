package middleware

import (
	"io"
	"net/http"
	"time"
)

type bodyReadDeadline struct {
	io.ReadCloser
	controller *http.ResponseController
	timeout    time.Duration
	http1      bool
}

func (b *bodyReadDeadline) Read(p []byte) (int, error) {
	if err := b.controller.SetReadDeadline(time.Now().Add(b.timeout)); err != nil {
		return 0, err
	}

	n, err := b.ReadCloser.Read(p)
	if err != io.EOF && (b.http1 || err != nil) {
		// HTTP/1 may drain the original body directly while writing the
		// response or finishing the request. Keep its deadline until EOF.
		return n, err
	}
	if clearErr := b.controller.SetReadDeadline(time.Time{}); clearErr != nil {
		return n, clearErr
	}
	return n, err
}

func BodyReadTimeout(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			body := &bodyReadDeadline{
				ReadCloser: r.Body,
				controller: http.NewResponseController(w),
				timeout:    timeout,
				http1:      r.ProtoMajor == 1,
			}
			if body.http1 {
				// Bound cleanup even when the handler never calls Read.
				_ = body.controller.SetReadDeadline(time.Now().Add(timeout))
			}
			r.Body = body
		}
		next.ServeHTTP(w, r)
	})
}
