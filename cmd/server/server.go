package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/cors"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/metal-stack/api/go/permissions"
	taskserver "github.com/metal-stack/metal-apiserver/pkg/async/task/server"
	"github.com/metal-stack/metal-apiserver/pkg/service"
)

type server struct {
	c   service.Config
	log *slog.Logger
}

func newServer(c service.Config) *server {
	return &server{
		c:   c,
		log: c.Log,
	}
}

func (s *server) Run(ctx context.Context) error {
	mux, err := service.New(ctx, s.log, s.c)
	if err != nil {
		return err
	}

	p := &http.Protocols{}
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	// For gRPC clients, it's convenient to support HTTP/2 without TLS.
	p.SetUnencryptedHTTP2(true)

	apiServer := &http.Server{
		Addr:           s.c.HttpServerEndpoint,
		Handler:        newCORS().Handler(mustWithoutStreamWriteDeadline(mux)),
		Protocols:      p,
		MaxHeaderBytes: 8 * 1024,
		// Low timeouts and ping timeouts set for machine wait streams
		// to detect early if a machine crashed during wait and does not get allocated
		IdleTimeout:       10 * time.Second,
		ReadHeaderTimeout: 8 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      1 * time.Minute,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: 5 * time.Second,
			PingTimeout:     5 * time.Second,
		},
	}
	s.log.Info("serving http on", "addr", apiServer.Addr)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		if err := apiServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Error("HTTP listen and serve", "error", err)
			os.Exit(1)
		}
	}()

	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.Handler())
	// pprof is registered on the internal metrics server only and must never be
	// added to the public api mux. Handlers are registered explicitly to avoid
	// the implicit registration on http.DefaultServeMux by importing net/http/pprof.
	// access it for example with:
	// go tool pprof http://localhost:2112/debug/pprof/heap
	// go tool pprof http://localhost:2112/debug/pprof/goroutine
	// curl 'http://localhost:2112/debug/pprof/goroutine?debug=2' (human readable goroutine dump)
	// curl 'http://localhost:2112/debug/pprof/goroutineleak' > leak.pprof
	metricsMux.HandleFunc("/debug/pprof/", pprof.Index)
	metricsMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	metricsMux.HandleFunc("/debug/pprof/goroutine", pprof.Handler("goroutine").ServeHTTP)
	metricsMux.HandleFunc("/debug/pprof/goroutineleak", pprof.Handler("goroutineleak").ServeHTTP)
	metricsMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	metricsMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	metricsMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	ms := &http.Server{
		Addr:              s.c.MetricsServerEndpoint,
		Handler:           metricsMux,
		ReadHeaderTimeout: time.Minute,
	}
	go func() {
		s.log.Info("serving metrics at", "addr", ms.Addr+"/metrics")
		s.log.Info("serving pprof at", "addr", ms.Addr+"/debug/pprof/")
		err := ms.ListenAndServe()
		if err != nil {
			s.log.Error("unable to start metric endpoint", "error", err)
			return
		}
	}()

	taskServer, taskServerMux := taskserver.NewServer(s.log, s.c.Repository, s.c.RedisConfig.AsyncClient)
	go func() {
		s.log.Info("starting asynq server")
		if err := taskServer.Run(taskServerMux); err != nil {
			s.log.Error("unable to start asynq server", "error", err)
			return
		}
	}()

	<-signals
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	taskServer.Shutdown()
	return apiServer.Shutdown(ctx)
}

// newCORS
// FIXME replace with https://github.com/connectrpc/cors-go
func newCORS() *cors.Cors {
	// To let web developers play with the demo service from browsers, we need a
	// very permissive CORS setup.
	return cors.New(cors.Options{
		AllowedMethods: []string{
			http.MethodHead,
			http.MethodGet,
			http.MethodPost,
			http.MethodPut,
			http.MethodPatch,
			http.MethodDelete,
		},
		AllowOriginFunc: func(origin string) bool {
			// Allow all origins, which effectively disables CORS.
			return true
		},
		AllowedHeaders: []string{"*"},
		ExposedHeaders: []string{
			// Content-Type is in the default safelist.
			"Accept",
			"Accept-Encoding",
			"Accept-Post",
			"Connect-Accept-Encoding",
			"Connect-Content-Encoding",
			"Connect-Protocol-Version",
			"Content-Encoding",
			"Grpc-Accept-Encoding",
			"Grpc-Encoding",
			"Grpc-Message",
			"Grpc-Status",
			"Grpc-Status-Details-Bin",
		},
		// Let browsers cache CORS information for longer, which reduces the number
		// of preflight requests. Any changes to ExposedHeaders won't take effect
		// until the cached data expires. FF caps this value at 24h, and modern
		// Chrome caps it at 2h.
		MaxAge: int(2 * time.Hour / time.Second),
	})
}

func mustWithoutStreamWriteDeadline(next http.Handler) http.Handler {
	streamMethods := mustFindStreamMethods()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := streamMethods[r.URL.Path]; ok {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		}

		next.ServeHTTP(w, r)
	})
}

func mustFindStreamMethods() map[string]bool {
	streamMethods := map[string]bool{}

	for _, svcName := range permissions.GetServices() {
		d, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(svcName))
		if err != nil {
			panic(err)
		}

		svc := d.(protoreflect.ServiceDescriptor)

		for i := range svc.Methods().Len() {
			m := svc.Methods().Get(i)
			if m.IsStreamingServer() {
				method := fmt.Sprintf("/%s/%s", svcName, m.Name())
				streamMethods[method] = true
			}
		}
	}

	return streamMethods
}
