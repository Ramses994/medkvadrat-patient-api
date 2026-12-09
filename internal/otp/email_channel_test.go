package otp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/medkvadrat/medkvadrat-patient-api/internal/config"
)

func TestSMTPErrorCode(t *testing.T) {
	cases := map[string]error{
		"timeout":  fmt.Errorf("smtp dial: %w", os.ErrDeadlineExceeded),
		"auth":     fmt.Errorf("%w: %w", errSMTPAuth, errors.New("unencrypted connection")),
		"rejected": fmt.Errorf("smtp rcpt: %w", &textproto.Error{Code: 550, Msg: "mailbox unavailable"}),
		"other":    errors.New("smtp not configured"),
	}
	for want, err := range cases {
		if got := SMTPErrorCode(err); got != want {
			t.Fatalf("%v: got %s, want %s", err, got, want)
		}
	}
	if got := SMTPErrorCode(&textproto.Error{Code: 535, Msg: "bad credentials"}); got != "auth" {
		t.Fatalf("535: got %s", got)
	}
}

func TestEmailChannel_SendStopsOnCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		close(accepted)
		defer c.Close()
		time.Sleep(30 * time.Second)
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	ch := NewEmailChannel(config.SMTPConfig{Host: host, Port: port, FromEmail: "from@example.test", TLSMode: "none"})
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- ch.Send(ctx, Patient{Email: "user@example.test"}, "123456")
	}()
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("smtp accept")
	}
	cancel()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("expected cancel error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Send did not return after cancel")
	}
}

func TestEmailChannel_StartTLSRequiredBeforeData(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	sawData := make(chan struct{}, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if _, err := c.Write([]byte("220 ready\r\n")); err != nil {
			return
		}
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			if strings.HasPrefix(cmd, "DATA") {
				sawData <- struct{}{}
				return
			}
			if _, err := c.Write([]byte("250 ok\r\n")); err != nil {
				return
			}
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	ch := NewEmailChannel(config.SMTPConfig{Host: host, Port: port, FromEmail: "from@example.test", TLSMode: "starttls"})
	err = ch.Send(context.Background(), Patient{Email: "user@example.test"}, "123456")
	if err == nil || !strings.Contains(err.Error(), "starttls") {
		t.Fatalf("err=%v", err)
	}
	select {
	case <-sawData:
		t.Fatal("the letter must not be sent without STARTTLS")
	default:
	}
}

func TestEmailChannel_QuitEOFAfterDataAccepted(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if _, err := c.Write([]byte("220 ready\r\n")); err != nil {
			return
		}
		br := bufio.NewReader(c)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "DATA"):
				if _, err := c.Write([]byte("354 go\r\n")); err != nil {
					return
				}
				for {
					body, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if strings.TrimRight(body, "\r\n") == "." {
						break
					}
				}
				_, _ = c.Write([]byte("250 accepted\r\n"))
				return
			default:
				if _, err := c.Write([]byte("250 ok\r\n")); err != nil {
					return
				}
			}
		}
	}()
	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	ch := NewEmailChannel(config.SMTPConfig{Host: host, Port: port, FromEmail: "from@example.test", TLSMode: "none"})
	if err := ch.Send(context.Background(), Patient{Email: "user@example.test"}, "123456"); err != nil {
		t.Fatal(err)
	}
}
