package ops

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"
)

// Handler は操作サービスの HTTP API。Traefik では公開せず、内部ネットワークからだけ使う。
// 呼び出しには共有トークン（Authorization: Bearer）が必要。
func Handler(s *Service, token string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })

	type refReq struct {
		Ref    Ref      `json:"ref"`
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
		To     string   `json:"to"`
		Spam   bool     `json:"spam"`
	}
	handle := func(path string, limit int64, f func(ctx context.Context, body []byte) error) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			body, err := io.ReadAll(r.Body)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
			defer cancel()
			start := time.Now()
			err = f(ctx, body)
			log.Printf("%s %v %s", path, err == nil, time.Since(start).Round(time.Millisecond))
			if err != nil {
				code := http.StatusBadGateway
				if errors.Is(err, ErrNotFound) {
					code = http.StatusConflict
				}
				writeErr(w, code, err)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true}`))
		})
	}
	decode := func(b []byte) (refReq, error) {
		var q refReq
		err := json.Unmarshal(b, &q)
		return q, err
	}
	handle("/v1/flags", 64<<10, func(ctx context.Context, b []byte) error {
		q, err := decode(b)
		if err != nil {
			return err
		}
		return s.Flags(ctx, q.Ref, q.Add, q.Remove)
	})
	handle("/v1/move", 64<<10, func(ctx context.Context, b []byte) error {
		q, err := decode(b)
		if err != nil {
			return err
		}
		return s.Move(ctx, q.Ref, q.To)
	})
	handle("/v1/delete", 64<<10, func(ctx context.Context, b []byte) error {
		q, err := decode(b)
		if err != nil {
			return err
		}
		return s.Delete(ctx, q.Ref)
	})
	handle("/v1/junk", 64<<10, func(ctx context.Context, b []byte) error {
		q, err := decode(b)
		if err != nil {
			return err
		}
		return s.Junk(ctx, q.Ref, q.Spam)
	})
	handle("/v1/send", 64<<20, func(ctx context.Context, b []byte) error {
		var q SendRequest
		if err := json.Unmarshal(b, &q); err != nil {
			return err
		}
		return s.Send(ctx, q)
	})

	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			got := []byte(r.Header.Get("Authorization"))
			if token == "" || subtle.ConstantTimeCompare(got, want) != 1 {
				writeErr(w, http.StatusUnauthorized, errors.New("unauthorized"))
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func writeErr(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
