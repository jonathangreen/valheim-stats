// valheim-stats follows a Valheim server's log and keeps per-player stats
// (deaths, sessions, playtime) in SQLite, posting joins, leaves, deaths and
// a nightly summary to a Discord webhook.
//
//	valheim-stats serve  -db stats.db -listen :5514   # live, from syslog (UDP)
//	valheim-stats replay -db stats.db < docker.log    # backfill/test; never posts
//	valheim-stats seed   -db stats.db seed-deaths.tsv # pre-tracking death totals
//	valheim-stats report -db stats.db
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	_ "time/tzdata" // the image has no zoneinfo; TZ comes from the environment
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	dbPath := fs.String("db", "stats.db", "SQLite database")
	listen := fs.String("listen", ":5514", "serve: UDP address for syslog")
	quiet := fs.Bool("q", false, "replay: don't print posts")
	fs.Parse(args)

	st, err := OpenStore(*dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()

	switch cmd {
	case "serve":
		err = serve(st, *listen)
	case "replay":
		err = replay(st, os.Stdin, *quiet)
	case "seed":
		if fs.NArg() != 1 {
			usage()
		}
		err = seed(st, fs.Arg(0))
	case "report":
		err = report(st, os.Stdout)
	default:
		usage()
	}
	if err != nil {
		log.Fatal(err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: valheim-stats serve|replay|seed|report [-db stats.db] [-listen :5514] [seed.tsv]")
	os.Exit(2)
}

func serve(st *Store, addr string) error {
	webhook := os.Getenv("DISCORD_WEBHOOK")
	var post func(time.Time, string)
	if webhook == "" {
		log.Print("DISCORD_WEBHOOK not set: posts are only logged")
		post = func(_ time.Time, msg string) { log.Printf("post: %s", msg) }
	} else {
		username := os.Getenv("DISCORD_USERNAME")
		if username == "" {
			username = "Valheim"
		}
		d := NewDiscord(webhook, username)
		post = func(_ time.Time, msg string) { log.Printf("post: %s", msg); d.Post(msg) }
	}
	tr, err := NewTracker(st, post, os.Getenv("JOIN_ADDRESS"))
	if err != nil {
		return err
	}
	if len(tr.online) > 0 {
		log.Printf("resuming with %d player(s) online", len(tr.online))
	}

	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	log.Printf("listening for syslog on udp %s", addr)

	lines := make(chan string, 4096)
	go func() {
		buf := make([]byte, 64*1024)
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				log.Printf("udp read: %v", err)
				close(lines)
				return
			}
			for _, l := range strings.Split(string(buf[:n]), "\n") {
				if l != "" {
					lines <- l
				}
			}
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	first := true
	for {
		select {
		case <-ctx.Done():
			log.Print("shutting down")
			pc.Close()
			return nil
		case now := <-tick.C:
			if err := tr.Tick(now); err != nil {
				log.Printf("tick: %v", err)
			}
		case l, ok := <-lines:
			if !ok {
				return fmt.Errorf("syslog listener stopped")
			}
			ev, ok := Parse(l, time.Local)
			if !ok {
				continue
			}
			if first {
				log.Printf("receiving log lines (first at %s)", ev.T.Format(time.DateTime))
				first = false
			}
			if err := tr.Handle(ev); err != nil {
				log.Printf("handle %q: %v", l, err)
			}
		}
	}
}

func replay(st *Store, r io.Reader, quiet bool) error {
	post := func(t time.Time, msg string) {
		if !quiet {
			// continuation lines of a multi-line post are indented under the first
			fmt.Printf("%s  %s\n", t.Format("2006-01-02 15:04:05"), strings.ReplaceAll(msg, "\n", "\n"+strings.Repeat(" ", 21)))
		}
	}
	tr, err := NewTracker(st, post, os.Getenv("JOIN_ADDRESS"))
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		ev, ok := Parse(sc.Text(), time.Local)
		if !ok {
			continue
		}
		if err := tr.Handle(ev); err != nil {
			return fmt.Errorf("%q: %w", sc.Text(), err)
		}
	}
	return sc.Err()
}

// seed loads "name<TAB>deaths..." lines; '#' comments and a "name" header are skipped.
func seed(st *Store, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(strings.TrimRight(line, "\r"), "\t")
		if len(f) < 2 || strings.HasPrefix(f[0], "#") || f[0] == "name" {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(f[1]))
		if err != nil {
			return fmt.Errorf("%s: bad count in %q", path, line)
		}
		if err := st.SetSeed(f[0], n); err != nil {
			return err
		}
		log.Printf("seed: %s = %d", f[0], n)
	}
	return nil
}

func report(st *Store, w io.Writer) error {
	stats, err := st.Report(time.Now())
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "player\tdeaths (lifetime)\tdeaths (tracked)\tsessions\thours\tdeaths/session\tdeaths/hour\t")
	for _, s := range stats {
		hours := s.Played.Hours()
		perSession, perHour := "-", "-"
		if s.Sessions > 0 {
			perSession = fmt.Sprintf("%.1f", float64(s.Tracked)/float64(s.Sessions))
		}
		if hours > 0 {
			perHour = fmt.Sprintf("%.1f", float64(s.Tracked)/hours)
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%.1f\t%s\t%s\t\n", s.Name, s.Lifetime, s.Tracked, s.Sessions, hours, perSession, perHour)
	}
	return tw.Flush()
}
