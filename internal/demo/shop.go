// Package demo is a make-believe shop with visitors and a payment provider, so
// that there is something to see without an app of one's own.
package demo

import (
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"
)

// webhookSecret is shared by the shop and the payment provider of the demo.
const webhookSecret = "only-for-the-demo"

func sign(body []byte) string {
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Shop sells spices. It has a bug: it still expects a voucher to be a word,
// and the payment provider has started to send an object.
type Shop struct {
	mu       sync.Mutex
	fixed    bool
	paid     map[string]Order
	watchers map[chan Order]struct{}
}

// Order is a paid order.
type Order struct {
	Number  string `json:"order"`
	Amount  int    `json:"amount"` // cents
	Voucher string `json:"voucher,omitempty"`
}

type oldPayment struct {
	Order   string `json:"order"`
	Amount  int    `json:"amount"`
	Voucher string `json:"voucher"`
}

type newPayment struct {
	Order   string `json:"order"`
	Amount  int    `json:"amount"`
	Voucher struct {
		Code   string `json:"code"`
		Amount int    `json:"amount"`
	} `json:"voucher"`
}

func (s *Shop) read(body []byte) (Order, error) {
	s.mu.Lock()
	fixed := s.fixed
	s.mu.Unlock()
	if !fixed {
		var p oldPayment
		err := json.Unmarshal(body, &p)
		return Order{Number: p.Order, Amount: p.Amount, Voucher: p.Voucher}, err
	}
	var p newPayment
	err := json.Unmarshal(body, &p)
	return Order{Number: p.Order, Amount: p.Amount, Voucher: p.Voucher.Code}, err
}

//go:embed shop.html
var shopPage []byte

//go:embed shop.css
var shopStyle []byte

//go:embed shop.js
var shopScript []byte

type product struct {
	Name  string `json:"name"`
	From  string `json:"from"`
	Grams int    `json:"grams"`
	Price int    `json:"price"`
}

var products = []product{
	{"Tellicherry pepper", "Kerala", 50, 640},
	{"Smoked paprika", "Extremadura", 75, 520},
	{"Green cardamom", "Guatemala", 40, 890},
	{"Ceylon cinnamon", "Galle", 60, 710},
	{"Urfa chilli", "Şanlıurfa", 50, 780},
	{"Fennel pollen", "Tuscany", 15, 1190},
}

// NewShop returns a shop without orders.
func NewShop() *Shop {
	return &Shop{paid: make(map[string]Order), watchers: make(map[chan Order]struct{})}
}

// Handler returns the shop's website.
func (s *Shop) Handler() http.Handler {
	mux := http.NewServeMux()
	static := func(kind string, content []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", kind+"; charset=utf-8")
			w.Write(content)
		}
	}
	mux.HandleFunc("GET /{$}", static("text/html", shopPage))
	mux.HandleFunc("GET /shop.css", static("text/css", shopStyle))
	mux.HandleFunc("GET /shop.js", static("text/javascript", shopScript))
	mux.HandleFunc("GET /api/products", func(w http.ResponseWriter, r *http.Request) {
		think(15 * time.Millisecond)
		list := products
		if name := r.URL.Query().Get("from"); name != "" {
			list = slices.DeleteFunc(slices.Clone(list), func(p product) bool { return p.From != name })
		}
		reply(w, 200, list)
	})
	mux.HandleFunc("GET /api/report", func(w http.ResponseWriter, _ *http.Request) {
		think(3 * time.Second)
		s.mu.Lock()
		defer s.mu.Unlock()
		total := 0
		for _, order := range s.paid {
			total += order.Amount
		}
		reply(w, 200, map[string]int{"orders": len(s.paid), "total": total})
	})
	mux.HandleFunc("GET /api/orders", s.orders)
	mux.HandleFunc("GET /api/fix", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		reply(w, 200, map[string]bool{"fixed": s.fixed})
	})
	mux.HandleFunc("PUT /api/fix", func(w http.ResponseWriter, r *http.Request) {
		var change struct{ Fixed bool }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1000)).Decode(&change); err != nil {
			reply(w, 400, map[string]string{"error": err.Error()})
			return
		}
		s.mu.Lock()
		s.fixed = change.Fixed
		s.mu.Unlock()
		reply(w, 200, map[string]bool{"fixed": change.Fixed})
	})
	mux.HandleFunc("POST /webhooks/payments", s.payment)
	return http.NewCrossOriginProtection().Handler(mux)
}

func (s *Shop) payment(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		reply(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if !hmac.Equal([]byte(r.Header.Get("Tillpost-Signature")), []byte(sign(body))) {
		reply(w, 401, map[string]string{"error": "the signature does not belong to this body"})
		return
	}
	think(40 * time.Millisecond)
	order, err := s.read(body)
	if err != nil {
		reply(w, 500, map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	_, again := s.paid[order.Number]
	s.paid[order.Number] = order
	if !again {
		for c := range s.watchers {
			select {
			case c <- order:
			default:
			}
		}
	}
	s.mu.Unlock()
	reply(w, 200, map[string]any{"order": order.Number, "state": "paid", "seen_before": again})
}

// orders streams the paid orders to the page.
func (s *Shop) orders(w http.ResponseWriter, r *http.Request) {
	c := make(chan Order, 16)
	s.mu.Lock()
	s.watchers[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.watchers, c)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	out.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case order := <-c:
			text, _ := json.Marshal(order)
			fmt.Fprintf(w, "data: %s\n\n", text)
			out.Flush()
		}
	}
}

func think(d time.Duration) { time.Sleep(d/2 + rand.N(d)) }

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
