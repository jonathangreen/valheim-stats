package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"
)

// Discord posts messages to a webhook in order, from one goroutine, retrying
// through short outages (e.g. the nightly UniFi update) so the log reader
// never blocks on the network.
type Discord struct {
	url      string
	username string
	queue    chan string
	client   *http.Client
}

func NewDiscord(url, username string) *Discord {
	d := &Discord{url: url, username: username, queue: make(chan string, 256), client: &http.Client{Timeout: 15 * time.Second}}
	go d.run()
	return d
}

func (d *Discord) Post(msg string) {
	select {
	case d.queue <- msg:
	default:
		log.Printf("discord queue full; dropped: %s", msg)
	}
}

func (d *Discord) run() {
	for msg := range d.queue {
		d.send(msg)
	}
}

func (d *Discord) send(msg string) {
	body, _ := json.Marshal(map[string]any{
		"username":         d.username,
		"content":          msg,
		"allowed_mentions": map[string]any{"parse": []string{}}, // never ping anyone
	})
	giveUp := time.Now().Add(15 * time.Minute)
	backoff := 5 * time.Second
	for {
		wait := backoff
		resp, err := d.client.Post(d.url, "application/json", bytes.NewReader(body))
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			switch {
			case resp.StatusCode < 300:
				return
			case resp.StatusCode == http.StatusTooManyRequests:
				if s, e := strconv.ParseFloat(resp.Header.Get("Retry-After"), 64); e == nil {
					wait = time.Duration(s*float64(time.Second)) + 100*time.Millisecond
				}
			case resp.StatusCode < 500:
				log.Printf("discord rejected post (HTTP %d); dropped: %s", resp.StatusCode, msg)
				return
			}
			err = errStatus(resp.StatusCode)
		}
		if time.Now().Add(wait).After(giveUp) {
			log.Printf("discord unreachable (%v); dropped: %s", err, msg)
			return
		}
		time.Sleep(wait)
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}

type errStatus int

func (e errStatus) Error() string { return "HTTP " + strconv.Itoa(int(e)) }
