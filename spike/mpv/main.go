package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

const sockPath = "/tmp/ytm-spike.sock"

type ipcMessage struct {
	Event     string `json:"event,omitempty"`
	ID        int    `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Data      any    `json:"data,omitempty"`
	Error     string `json:"error,omitempty"`
	RequestID int    `json:"request_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	FileError string `json:"file_error,omitempty"`
	Playlist  int    `json:"playlist_entry_id,omitempty"`
}

func main() {
	extraFlags := flag.String("extra-flags", "", "comma-separated extra flags to pass to mpv")
	observeSec := flag.Int("timeout", 60, "observation timeout in seconds")
	flag.Parse()

	_ = os.Remove(sockPath)

	args := []string{
		"--idle=yes",
		"--no-video",
		"--input-ipc-server=" + sockPath,
		"--msg-level=all=v",
	}
	if *extraFlags != "" {
		for _, f := range strings.Split(*extraFlags, ",") {
			f = strings.TrimSpace(f)
			if f != "" {
				args = append(args, f)
			}
		}
	}

	fmt.Printf("Spawning: mpv %s\n", strings.Join(args, " "))
	cmd := exec.Command("mpv", args...)

	var mpvOut bytes.Buffer
	cmd.Stdout = &mpvOut
	cmd.Stderr = &mpvOut

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "failed to start mpv: %v\n", err)
		os.Exit(1)
	}

	defer func() {
		_ = os.Remove(sockPath)
	}()

	conn, err := waitForSocket(sockPath, 5*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "socket wait failed: %v\nmpv output:\n%s\n", err, mpvOut.String())
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		os.Exit(1)
	}
	defer conn.Close()

	msgCh := make(chan string, 256)
	errCh := make(chan error, 1)
	go readLines(conn, msgCh, errCh)

	send := func(payload any) error {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		b = append(b, '\n')
		_, err = conn.Write(b)
		return err
	}

	// Step 3: exact command {"command":["get_property","mpv-version"]}
	if err := send(map[string]any{
		"command": []any{"get_property", "mpv-version"},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "send get_property failed: %v\n", err)
		os.Exit(1)
	}

	versionTimeout := time.After(3 * time.Second)
	for {
		select {
		case line := <-msgCh:
			var m ipcMessage
			if err := json.Unmarshal([]byte(line), &m); err == nil && m.Event != "" {
				fmt.Printf("initial event: %s\n", line)
				continue
			}
			fmt.Printf("get_property mpv-version reply: %s\n", line)
		case err := <-errCh:
			fmt.Fprintf(os.Stderr, "ipc read error: %v\n", err)
			os.Exit(1)
		case <-versionTimeout:
			fmt.Fprintf(os.Stderr, "timeout waiting for mpv-version reply\n")
			os.Exit(1)
		}
		break
	}

	// Register property observers with request_id to demonstrate correlation & capture events.
	observers := []struct {
		id   int
		prop string
		req  int
	}{
		{1, "time-pos", 101},
		{2, "duration", 102},
		{3, "pause", 103},
	}
	for _, obs := range observers {
		if err := send(map[string]any{
			"command":    []any{"observe_property", obs.id, obs.prop},
			"request_id": obs.req,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "observe_property %s failed: %v\n", obs.prop, err)
			os.Exit(1)
		}
	}

	// Step 4: resolve playable URL via yt-dlp
	ytdlStart := time.Now()
	ytCmd := exec.Command("yt-dlp", "--flat-playlist", "-j", "ytsearch1:lofi hip hop radio")
	ytOut, err := ytCmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			fmt.Fprintf(os.Stderr, "yt-dlp failed: %v\nstderr: %s\n", err, string(ee.Stderr))
		} else {
			fmt.Fprintf(os.Stderr, "yt-dlp failed: %v\n", err)
		}
		_ = send(map[string]any{"command": []any{"quit"}})
		_ = cmd.Wait()
		os.Exit(1)
	}
	ytdlDur := time.Since(ytdlStart)

	firstLine := strings.SplitN(strings.TrimSpace(string(ytOut)), "\n", 2)[0]
	var ytResult struct {
		Title      string `json:"title"`
		WebpageURL string `json:"webpage_url"`
		ID         string `json:"id"`
	}
	if err := json.Unmarshal([]byte(firstLine), &ytResult); err != nil {
		fmt.Fprintf(os.Stderr, "parse yt-dlp json failed: %v\nraw: %s\n", err, firstLine)
		_ = send(map[string]any{"command": []any{"quit"}})
		_ = cmd.Wait()
		os.Exit(1)
	}
	fmt.Printf("yt-dlp resolved in %s: title=%q url=%s\n", ytdlDur.Round(time.Millisecond), ytResult.Title, ytResult.WebpageURL)

	// Step 5: send loadfile
	loadSentAt := time.Now()
	if err := send(map[string]any{
		"command":    []any{"loadfile", ytResult.WebpageURL},
		"request_id": 200,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "send loadfile failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Sent loadfile at %s\n", loadSentAt.Format(time.RFC3339Nano))

	// Step 6 & 7: observe IPC events for up to timeout
	deadline := time.NewTimer(time.Duration(*observeSec) * time.Second)
	defer deadline.Stop()

	var firstTimePosLatency time.Duration
	var gotFirstTimePos bool
	var firstNonZeroLatency time.Duration
	var gotFirstNonZero bool
	timePosCount := 0

	done := false
	for !done {
		select {
		case line := <-msgCh:
			elapsed := time.Since(loadSentAt).Round(time.Millisecond)
			var msg ipcMessage
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				fmt.Printf("[+%s] raw: %s\n", elapsed, line)
				continue
			}

			switch msg.Event {
			case "start-file", "file-loaded", "end-file":
				fmt.Printf("[+%s] EVENT %s: %s\n", elapsed, msg.Event, line)
				if msg.Event == "end-file" {
					done = true
				}
			case "property-change":
				switch msg.Name {
				case "time-pos":
					if msg.Data != nil {
						timePosCount++
						if !gotFirstTimePos {
							gotFirstTimePos = true
							firstTimePosLatency = time.Since(loadSentAt)
							fmt.Printf("[+%s] EVENT first time-pos: %s\n", elapsed, line)
						} else if timePosCount <= 5 || timePosCount%20 == 0 {
							fmt.Printf("[+%s] EVENT time-pos (#%d): %s\n", elapsed, timePosCount, line)
						}
						if !gotFirstNonZero {
							if v, ok := msg.Data.(float64); ok && v > 0 {
								gotFirstNonZero = true
								firstNonZeroLatency = time.Since(loadSentAt)
								fmt.Printf("[+%s] EVENT first non-zero time-pos: %s\n", elapsed, line)
							}
						}
					} else {
						fmt.Printf("[+%s] EVENT time-pos (nil): %s\n", elapsed, line)
					}
				case "duration", "pause":
					fmt.Printf("[+%s] EVENT %s: %s\n", elapsed, msg.Name, line)
				}
			default:
				if msg.RequestID != 0 || msg.Error != "" {
					fmt.Printf("[+%s] REPLY: %s\n", elapsed, line)
				}
			}

		case err := <-errCh:
			fmt.Printf("IPC closed/error: %v\n", err)
			done = true

		case <-deadline.C:
			fmt.Printf("Observation timeout (%ds) reached.\n", *observeSec)
			done = true
		}
	}

	fmt.Println("--- Summary ---")
	fmt.Printf("yt-dlp search latency: %s\n", ytdlDur.Round(time.Millisecond))
	if gotFirstTimePos {
		fmt.Printf("loadfile -> first time-pos (non-nil): %s\n", firstTimePosLatency.Round(time.Millisecond))
	} else {
		fmt.Println("loadfile -> first time-pos: NOT OBSERVED")
	}
	if gotFirstNonZero {
		fmt.Printf("loadfile -> first time-pos (>0): %s\n", firstNonZeroLatency.Round(time.Millisecond))
	}
	fmt.Printf("total time-pos events observed: %d\n", timePosCount)

	// Step 8: send quit and clean up
	_ = send(map[string]any{"command": []any{"quit"}, "request_id": 999})
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()
	select {
	case err := <-waitDone:
		fmt.Printf("mpv exited cleanly (err=%v)\n", err)
	case <-time.After(3 * time.Second):
		fmt.Println("mpv did not exit in 3s, killing process")
		_ = cmd.Process.Kill()
		_ = <-waitDone
	}
}

func waitForSocket(path string, timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			conn, err := net.Dial("unix", path)
			if err == nil {
				return conn, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("timed out waiting for %s", path)
}

func readLines(r io.Reader, out chan<- string, errCh chan<- error) {
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 0, 64*1024)
	scanner.Buffer(buf, 1024*1024)
	for scanner.Scan() {
		out <- scanner.Text()
	}
	if err := scanner.Err(); err != nil {
		errCh <- err
	} else {
		errCh <- io.EOF
	}
}
