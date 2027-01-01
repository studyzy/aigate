//
//
// Tencent is pleased to support the open source community by making Tencent Cloud AIGate available.
//
// Copyright (C) 2026 Tencent.
// All rights reserved.
//
// If you have downloaded a copy of the Tencent Cloud AIGate source code from Tencent,
// please note that Tencent Cloud AIGate source code is licensed under the Apache 2.0 License,
// A copy of the Apache 2.0 License is included in this file.
//
//

package provider

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpstreamTransportPoolDefaults(t *testing.T) {
	tr := newUpstreamTransport(UpstreamPoolOptions{})
	t.Cleanup(tr.CloseIdleConnections)

	if tr.Proxy != nil {
		t.Error("Proxy is non-nil, want nil")
	}
	if tr.DialContext == nil {
		t.Error("DialContext = nil, want non-nil")
	}
	if tr.MaxIdleConns != 256 {
		t.Errorf("MaxIdleConns = %d, want 256", tr.MaxIdleConns)
	}
	if tr.MaxIdleConnsPerHost != 32 {
		t.Errorf("MaxIdleConnsPerHost = %d, want 32", tr.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != 30*time.Second {
		t.Errorf("IdleConnTimeout = %v, want 30s", tr.IdleConnTimeout)
	}
	if tr.TLSHandshakeTimeout != 10*time.Second {
		t.Errorf("TLSHandshakeTimeout = %v, want 10s", tr.TLSHandshakeTimeout)
	}
	if tr.MaxConnsPerHost != 0 {
		t.Errorf("MaxConnsPerHost = %d, want 0", tr.MaxConnsPerHost)
	}
	if tr.ExpectContinueTimeout != 0 {
		t.Errorf("ExpectContinueTimeout = %v, want 0", tr.ExpectContinueTimeout)
	}
	if tr.ForceAttemptHTTP2 {
		t.Error("ForceAttemptHTTP2 = true, want false")
	}

	custom := newUpstreamTransport(UpstreamPoolOptions{MaxIdleConnsPerHost: 128, HTTP2: true})
	t.Cleanup(custom.CloseIdleConnections)
	if custom.MaxIdleConnsPerHost != 128 {
		t.Errorf("custom MaxIdleConnsPerHost = %d, want 128", custom.MaxIdleConnsPerHost)
	}
	if !custom.ForceAttemptHTTP2 {
		t.Error("custom ForceAttemptHTTP2 = false, want true")
	}
}

func TestUpstreamTransportPoolConcurrencyReuse(t *testing.T) {
	withAllowPrivateUpstreams(t)

	var newConns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(30 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()

	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())

	tr := newUpstreamTransport(UpstreamPoolOptions{MaxIdleConnsPerHost: 32})
	tr.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}

	runRound := func() int32 {
		before := newConns.Load()
		var wg sync.WaitGroup
		errs := make(chan error, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := client.Get(srv.URL)
				if err != nil {
					errs <- err
					return
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("status = %d, want 200", resp.StatusCode)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("request failed: %v", err)
		}
		return newConns.Load() - before
	}

	round1 := runRound()
	round2 := runRound()
	t.Logf("round 1 new connections = %d, round 2 new connections = %d", round1, round2)
	if round2 > 5 {
		t.Fatalf("round 2 opened %d new connections, want <= 5 (idle connections should be reused)", round2)
	}
}

func TestUpstreamTransportMaxIdleConnsScalesWithPerHost(t *testing.T) {
	if got := newUpstreamTransport(UpstreamPoolOptions{MaxIdleConnsPerHost: 512}).MaxIdleConns; got != 1024 {
		t.Fatalf("MaxIdleConns for per-host 512 = %d, want 1024", got)
	}
}
