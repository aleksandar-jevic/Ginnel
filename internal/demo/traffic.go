package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"sync"
	"time"
)

// Traffic visits the shop at its public address until ctx ends. All
// connections go to addr, so that the made-up host name needs no DNS.
func Traffic(ctx context.Context, url, addr string) {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", addr)
		},
	}}
	var wg sync.WaitGroup
	wg.Go(func() { payments(ctx, client, url) })
	wg.Go(func() { visitors(ctx, client, url) })
	wg.Go(func() { watcher(ctx, client, url) })
	wg.Go(func() {
		for pause(ctx, 17*time.Second) {
			get(ctx, client, url+"/api/report", "Tablet in the back room")
		}
	})
	wg.Wait()
}

// payments plays the payment provider. Every fourth order was paid with a
// voucher. If the shop answers with an error, the message is sent again after a
// while, up to three times, as such services do.
func payments(ctx context.Context, client *http.Client, url string) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for number := 1041; pause(ctx, 2800*time.Millisecond); number++ {
		p := products[rand.N(len(products))]
		payment := map[string]any{
			"event":    "payment.succeeded",
			"order":    fmt.Sprint("P-", number),
			"amount":   p.Price * (1 + rand.N(3)),
			"currency": "EUR",
			"items":    []string{p.Name},
		}
		if number%4 == 0 {
			payment["voucher"] = map[string]any{"code": "WINTER", "amount": 200}
		}
		body, _ := json.Marshal(payment)
		wg.Go(func() {
			wait := 6 * time.Second
			for attempt := 1; attempt <= 3; attempt++ {
				if deliver(ctx, client, url, body, attempt) || !pause(ctx, wait) {
					return
				}
				wait *= 2
			}
		})
	}
}

func deliver(ctx context.Context, client *http.Client, url string, body []byte, attempt int) bool {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/webhooks/payments", bytes.NewReader(body))
	if err != nil {
		return false
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "Tillpost-Webhooks/2.3")
	r.Header.Set("Tillpost-Signature", sign(body))
	r.Header.Set("Tillpost-Attempt", fmt.Sprint(attempt))
	return do(client, r) < 300
}

func visitors(ctx context.Context, client *http.Client, url string) {
	paths := []string{
		"/", "/shop.css", "/shop.js", "/api/products", "/api/products?from=Kerala",
		"/api/products?from=Tuscany", "/api/products", "/wp-login.php",
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for pause(ctx, 1700*time.Millisecond) {
		wg.Go(func() { get(ctx, client, url+paths[rand.N(len(paths))], "Mozilla/5.0 (demo visitor)") })
	}
}

// watcher keeps the page with the live orders open for a while, again and again.
func watcher(ctx context.Context, client *http.Client, url string) {
	for pause(ctx, 4*time.Second) {
		visit, cancel := context.WithTimeout(ctx, 15*time.Second+rand.N(20*time.Second))
		get(visit, client, url+"/api/orders", "Mozilla/5.0 (demo visitor)")
		cancel()
	}
}

func get(ctx context.Context, client *http.Client, url, agent string) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return
	}
	r.Header.Set("User-Agent", agent)
	do(client, r)
}

func do(client *http.Client, r *http.Request) int {
	answer, err := client.Do(r)
	if err != nil {
		return http.StatusBadGateway
	}
	defer answer.Body.Close()
	io.Copy(io.Discard, answer.Body)
	return answer.StatusCode
}

// pause waits for about d and reports whether to go on.
func pause(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d/2 + rand.N(d)):
		return true
	}
}
