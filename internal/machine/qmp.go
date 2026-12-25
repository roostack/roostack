package machine

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"time"
)

// conn speaks JSON, a line at a time, to QEMU (its control protocol, QMP)
// or to the guest agent inside the machine. Both answer each command in
// turn. What they say is only ever read as data: a machine that has been
// broken into could answer anything.
type conn struct {
	c net.Conn
	r *bufio.Reader
}

// maxAnswer is the longest answer read from either.
const maxAnswer = 4 << 20

// dialQMP connects to QEMU's control socket.
func dialQMP(ctx context.Context, path string) (*conn, error) {
	c, err := dial(ctx, path)
	if err != nil {
		return nil, err
	}
	// Its greeting, once the caller before has gone.
	c.deadline(ctx, 10*time.Second)
	if _, err = c.line(); err == nil {
		err = c.call(ctx, "qmp_capabilities", nil, nil)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// dialGuest connects to the guest agent. An answer to an earlier caller
// who didn't wait may still be on its way, so it's asked to repeat a
// number first, and what comes before that is dropped.
func dialGuest(ctx context.Context, path string) (*conn, error) {
	c, err := dial(ctx, path)
	if err != nil {
		return nil, err
	}
	id := rand.Int64N(1 << 50)
	c.deadline(ctx, 10*time.Second)
	if err = c.send("guest-sync", map[string]any{"id": id}); err == nil {
		for {
			var line []byte
			if line, err = c.line(); err != nil {
				break
			}
			var a struct{ Return any }
			if json.Unmarshal(line, &a) == nil {
				if n, ok := a.Return.(float64); ok && int64(n) == id {
					return c, nil
				}
			}
		}
	}
	c.Close()
	return nil, fmt.Errorf("Home Assistant's virtual machine isn't answering yet: %w", err)
}

func dial(ctx context.Context, path string) (*conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	return &conn{c: c, r: bufio.NewReader(c)}, nil
}

func (c *conn) Close() error { return c.c.Close() }

// deadline is the context's, or in at most limit.
func (c *conn) deadline(ctx context.Context, limit time.Duration) {
	at := time.Now().Add(limit)
	if d, ok := ctx.Deadline(); ok && d.Before(at) {
		at = d
	}
	c.c.SetDeadline(at)
}

func (c *conn) send(command string, args any) error {
	m := map[string]any{"execute": command}
	if args != nil {
		m["arguments"] = args
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = c.c.Write(append(b, '\n'))
	return err
}

func (c *conn) line() ([]byte, error) {
	var out []byte
	for {
		part, err := c.r.ReadSlice('\n')
		out = append(out, part...)
		if err == nil {
			return out, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
		if len(out) > maxAnswer {
			return nil, errors.New("the answer is too long")
		}
	}
}

// commandError is QEMU or the guest agent refusing a command.
type commandError struct{ Command, Desc string }

func (e *commandError) Error() string { return e.Command + ": " + e.Desc }

// call runs a command, passing over events, and reads its answer into out.
func (c *conn) call(ctx context.Context, command string, args, out any) error {
	return c.callFor(ctx, 30*time.Second, command, args, out)
}

func (c *conn) callFor(ctx context.Context, limit time.Duration, command string, args, out any) error {
	c.deadline(ctx, limit)
	if err := c.send(command, args); err != nil {
		return fmt.Errorf("%s: %w", command, err)
	}
	for {
		line, err := c.line()
		if err != nil {
			return fmt.Errorf("%s: %w", command, err)
		}
		var a struct {
			Return json.RawMessage `json:"return"`
			Error  *struct {
				Desc string `json:"desc"`
			} `json:"error"`
		}
		if err := json.Unmarshal(line, &a); err != nil {
			return fmt.Errorf("%s: %w", command, err)
		}
		switch {
		case a.Error != nil:
			return &commandError{command, a.Error.Desc}
		case a.Return == nil: // an event
		case out == nil:
			return nil
		default:
			return json.Unmarshal(a.Return, out)
		}
	}
}

// guestRun runs a program in the machine through its guest agent and
// returns what it printed.
func guestRun(ctx context.Context, c *conn, path string, args ...string) ([]byte, error) {
	if args == nil {
		args = []string{} // it refuses null
	}
	var started struct{ PID int }
	if err := c.call(ctx, "guest-exec", map[string]any{"path": path, "arg": args, "capture-output": true}, &started); err != nil {
		return nil, err
	}
	for {
		var st struct {
			Exited   bool
			ExitCode int
			Out      string `json:"out-data"`
		}
		if err := c.call(ctx, "guest-exec-status", map[string]any{"pid": started.PID}, &st); err != nil {
			return nil, err
		}
		if st.Exited {
			if st.ExitCode != 0 {
				return nil, fmt.Errorf("%s ended with status %d", path, st.ExitCode)
			}
			return base64.StdEncoding.DecodeString(st.Out)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}
