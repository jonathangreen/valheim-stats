package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var halifax, _ = time.LoadLocation("America/Halifax")

func TestParse(t *testing.T) {
	cases := []struct {
		line string
		want Event
		ok   bool
	}{
		{"Nov 18 20:20:17 supervisord: valheim-server 11/18/2026 20:20:17: Got character ZDOID from Bjorn Ironside : 1234567890:1",
			Event{Kind: KSpawn, Name: "Bjorn Ironside", Peer: "1234567890"}, true},
		{"Nov 19 21:46:56 supervisord: valheim-server 11/19/2026 21:46:56: Got character ZDOID from Thorvald : -987654321:1677",
			Event{Kind: KSpawn, Name: "Thorvald", Peer: "-987654321"}, true},
		{"Nov 19 21:46:48 supervisord: valheim-server 11/19/2026 21:46:48: Got character ZDOID from Thorvald : 0:0",
			Event{Kind: KDeath, Name: "Thorvald"}, true},
		{"Nov 18 23:07:04 supervisord: valheim-server 11/18/2026 23:07:04: Destroying abandoned non persistent zdo 1234567890:38345 owner 1234567890",
			Event{Kind: KLeave, Peer: "1234567890"}, true},
		{"Nov 19 21:47:55 supervisord: valheim-server 11/19/2026 21:47:55:  Connections 3 ZDOS:861297  sent:2 recv:1005",
			Event{Kind: KConnections, N: 3}, true},
		{`Dec  5 21:47:12 supervisord: valheim-server 12/05/2026 21:47:12: Session "My Server" registered with join code 482915`,
			Event{Kind: KStarted, Code: "482915"}, true},
		{"Dec  8 04:30:00 supervisord: valheim-server 12/08/2026 04:30:00: Game - OnApplicationQuit",
			Event{Kind: KQuit}, true},
		// syslog packet form, as sent by busybox syslogd -R
		{"<14>Dec  9 20:00:01 supervisord: valheim-server 12/09/2026 20:00:01: Got character ZDOID from Freyja : 2468013579:1\n",
			Event{Kind: KSpawn, Name: "Freyja", Peer: "2468013579"}, true},
		{"Nov 19 21:47:38 supervisord: valheim-server 11/19/2026 21:47:38: Placed location TarPit3 in zone 26,111  duration 11.431 ms",
			Event{Kind: KNone}, true},
		// logfilter's echo of a matched line must not count twice
		{`Dec  6 11:57:32 supervisord: valheim-server I1206 11:57:32.446663     142 main.go:241] Running hook "/config/discord-notify.sh character" for "12/06/2026 11:57:32: Got character ZDOID from Freyja : 3141592653:1"`,
			Event{}, false},
		{"Dec  8 04:30:14 supervisord: valheim-server INFO - Shutdown complete", Event{}, false},
	}
	for _, c := range cases {
		got, ok := Parse(c.line, halifax)
		if ok != c.ok {
			t.Errorf("Parse(%q) ok = %v, want %v", c.line, ok, c.ok)
			continue
		}
		got.T = time.Time{}
		if got != c.want {
			t.Errorf("Parse(%q) = %+v, want %+v", c.line, got, c.want)
		}
	}
}

func TestMergeSessions(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 1, h, m, 0, 0, halifax) }
	conns := []Conn{
		{Start: at(20, 0), End: at(21, 0)},
		{Start: at(21, 10), End: at(22, 0)}, // back within 15m: same session
		{Start: at(22, 30), End: at(23, 0)}, // 30m later: new session
	}
	s := mergeSessions(conns, at(23, 59), 15*time.Minute)
	if len(s) != 2 || s[0].Played != 110*time.Minute || s[1].Played != 30*time.Minute {
		t.Fatalf("got %+v", s)
	}
}

// night replays a scripted evening and returns the posts.
func night(t *testing.T, lines []string) (*Tracker, []string) {
	t.Helper()
	st, err := OpenStore(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SetSeed("Thorvald", 71); err != nil {
		t.Fatal(err)
	}
	var posts []string
	tr, err := NewTracker(st, func(_ time.Time, m string) { posts = append(posts, m) }, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		ev, ok := Parse(l, halifax)
		if !ok {
			t.Fatalf("unparsed: %s", l)
		}
		if err := tr.Handle(ev); err != nil {
			t.Fatal(err)
		}
	}
	return tr, posts
}

func line(ts, msg string) string {
	return fmt.Sprintf("x supervisord: valheim-server 12/09/2026 %s: %s", ts, msg)
}

func TestEvening(t *testing.T) {
	_, posts := night(t, []string{
		line("20:00:00", "Got character ZDOID from Thorvald : 111:1"),
		line("20:05:00", "Got character ZDOID from Freyja : 222:1"),
		line("20:06:00", "Got character ZDOID from Astrid Ulfur : 333:1"),
		line("20:30:00", "Got character ZDOID from Thorvald : 0:0"),
		line("20:30:08", "Got character ZDOID from Thorvald : 111:900"), // respawn: no post
		line("20:40:00", "Got character ZDOID from Freyja : 0:0"),
		line("20:41:00", "Got character ZDOID from Freyja : 222:950"),
		line("21:00:00", "Destroying abandoned non persistent zdo 333:10 owner 333"),
		line("21:00:00", "Destroying abandoned non persistent zdo 333:11 owner 333"), // same leave
		line("21:05:00", "Got character ZDOID from Astrid Ulfur : 444:1"),          // back within 15m
		line("22:00:00", "Destroying abandoned non persistent zdo 111:5 owner 111"),
		line("22:00:00", "Destroying abandoned non persistent zdo 222:5 owner 222"),
		line("22:01:00", "Destroying abandoned non persistent zdo 444:5 owner 444"),
		line("22:10:00", " Connections 0 ZDOS:1  sent:0 recv:0"),
		line("22:20:00", " Connections 0 ZDOS:1  sent:0 recv:0"), // 19m empty: night over
	})
	want := []string{
		"🛡️ Thorvald joined the server · 1 player online",
		"🛡️ Freyja joined the server · 2 players online",
		"🛡️ Astrid Ulfur joined the server · 3 players online",
		"💀 Thorvald died (72 times · 1 tonight)",
		"💀 Freyja died (1 time · 1 tonight)",
		"👋 Astrid Ulfur left after 54m · 2 players online",
		"🛡️ Astrid Ulfur is back · 3 players online",
		"👋 Thorvald left after 2h 0m · 2 players online",
		"👋 Freyja left after 1h 55m · 1 player online",
		"👋 Astrid Ulfur left after 1h 50m · the server is empty",
		"🌙 That's a wrap! 2h 1m · 3 players · 2 deaths\n" +
			"Most deaths: Thorvald and Freyja (1 each) 💀\n" +
			"```\n" +
			"Player        Tonight  Total  Per hr\n" +
			"Thorvald            1     72     0.5\n" +
			"Freyja              1      1     0.5\n" +
			"Astrid Ulfur        0      0     0.0\n" +
			"```",
	}
	if got := strings.Join(posts, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("posts:\n%s\n\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func TestDeathRate(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 9, h, m, 0, 0, halifax) }
	tr, _ := night(t, []string{
		line("18:00:00", "Got character ZDOID from Thorvald : 111:1"),
		line("18:30:00", "Got character ZDOID from Thorvald : 0:0"),
	})
	if _, ok, _ := tr.deathRate("Thorvald", at(18, 30)); ok {
		t.Error("rate shown with only 30m of playtime")
	}
	tr, _ = night(t, []string{
		line("18:00:00", "Got character ZDOID from Thorvald : 111:1"),
		line("18:30:00", "Got character ZDOID from Thorvald : 0:0"),
		line("18:30:05", "Got character ZDOID from Thorvald : 111:2"),
		line("19:00:00", "Destroying abandoned non persistent zdo 111:5 owner 111"),
		line("20:00:00", "Got character ZDOID from Thorvald : 222:1"),
		line("20:30:00", "Got character ZDOID from Thorvald : 0:0"),
	})
	// 1h30m played (the 1h gap is not playtime), 2 tracked deaths; the seed of 71 is ignored
	if r, ok, _ := tr.deathRate("Thorvald", at(20, 30)); !ok || fmt.Sprintf("%.2f", r) != "1.33" {
		t.Errorf("rate = %v, %v; want 1.33", r, ok)
	}
}

func TestSummaryThreshold(t *testing.T) {
	solo := []string{
		line("20:00:00", "Got character ZDOID from Thorvald : 111:1"),
		line("21:00:00", "Destroying abandoned non persistent zdo 111:5 owner 111"),
		line("21:30:00", " Connections 0 ZDOS:1  sent:0 recv:0"),
	}
	_, posts := night(t, solo)
	if last := posts[len(posts)-1]; strings.HasPrefix(last, "🌙") {
		t.Errorf("summary posted for a 1-player night: %s", last)
	}
	duo := append([]string{line("19:59:00", "Got character ZDOID from Freyja : 222:1")}, solo...)
	duo = append(duo[:3], append([]string{line("21:00:00", "Destroying abandoned non persistent zdo 222:5 owner 222")}, duo[3:]...)...)
	_, posts = night(t, duo)
	if last := posts[len(posts)-1]; !strings.HasPrefix(last, "🌙") || !strings.Contains(last, "Not a single death tonight!") {
		t.Errorf("want a deathless summary for a 2-player night, last post: %s", last)
	}
}

func TestRestartClosesSessions(t *testing.T) {
	tr, posts := night(t, []string{
		line("02:00:00", "Got character ZDOID from Thorvald : 111:1"),
		line("03:20:00", "Lobby something"),
		// crash: no quit line, server comes back
		line("03:25:00", `Session "My Server" registered with join code 123456`),
		line("03:30:00", "Got character ZDOID from Thorvald : 555:1"), // within 15m of 03:20
	})
	if want := "🛡️ Thorvald is back · 1 player online"; posts[len(posts)-1] != want {
		t.Errorf("last post %q, want %q", posts[len(posts)-1], want)
	}
	conns, _ := tr.st.ConnectionsFor("Thorvald")
	if len(conns) != 2 || conns[0].Reason != "restart" || conns[0].End.In(halifax).Format("15:04") != "03:20" {
		t.Errorf("first connection not closed at the last line before the restart: %+v", conns[0])
	}
}

func TestMissedLeaveClosedByConnections(t *testing.T) {
	tr, posts := night(t, []string{
		line("20:00:00", "Got character ZDOID from Thorvald : 111:1"),
		line("20:10:00", " Connections 0 ZDOS:1  sent:0 recv:0"),
	})
	if len(tr.online) != 0 || !strings.Contains(posts[len(posts)-1], "(connection lost)") {
		t.Errorf("online=%d last=%q", len(tr.online), posts[len(posts)-1])
	}
}

func TestResumeAfterSidecarRestart(t *testing.T) {
	st, _ := OpenStore(":memory:")
	defer st.Close()
	noop := func(time.Time, string) {}
	tr, _ := NewTracker(st, noop, "")
	ev, _ := Parse(line("20:00:00", "Got character ZDOID from Thorvald : 111:1"), halifax)
	tr.Handle(ev)

	tr2, err := NewTracker(st, noop, "") // a fresh process on the same DB
	if err != nil {
		t.Fatal(err)
	}
	if len(tr2.online) != 1 || tr2.night == nil || tr2.night.Peak != 1 {
		t.Fatalf("state not restored: online=%d night=%+v", len(tr2.online), tr2.night)
	}
}
