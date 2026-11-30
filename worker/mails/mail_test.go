package mails

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/mail"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/gomail"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const serverString = `220 hello world
502 EH?
250 smtp.me at your service
250 Sender ok
250 Receiver ok
354 Go ahead
250 Data ok
221 Goodbye
`

func TestMain(m *testing.M) {
	if err := config.LoadTestFile(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestMails(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	setup := testutils.NewSetup(t, t.Name())

	inst := setup.GetTestInstance(&lifecycle.Options{Email: "me@me"})

	t.Run("mail send server", func(t *testing.T) {
		clientStrings := []string{`EHLO localhost
HELO localhost
MAIL FROM:<me@me>
RCPT TO:<you1@you>
DATA
Hey !!!
.
QUIT
`}

		expectedHeaders := map[string]string{
			"From":                      "me@me",
			"To":                        "you1@you",
			"Subject":                   "Up?",
			"Date":                      "Mon, 01 Jan 0001 00:00:00 +0000",
			"Content-Transfer-Encoding": "quoted-printable",
			"Content-Type":              "text/plain; charset=UTF-8",
			"Mime-Version":              "1.0",
			"X-Cozy":                    "cozy.example.com",
		}

		mailServer(t, serverString, clientStrings, expectedHeaders, func(host string, port int) error {
			msg := &mail.Options{
				From: &mail.Address{Email: "me@me"},
				To: []*mail.Address{
					{Email: "you1@you"},
				},
				Date:    &time.Time{},
				Subject: "Up?",
				Dialer: &gomail.DialerOptions{
					Host:       host,
					Port:       port,
					DisableTLS: true,
				},
				Parts: []*mail.Part{
					{
						Body: "Hey !!!",
						Type: "text/plain",
					},
				},
				Locale: "en",
			}
			j := &job.Job{JobID: "1", Domain: "cozy.example.com"}
			ctx, cancel := job.NewTaskContext("0", j, nil)
			defer cancel()
			return sendMail(ctx, msg, "cozy.example.com")
		})
	})

	t.Run("send template mail", func(t *testing.T) {
		clientStrings := []string{`EHLO localhost
HELO localhost
MAIL FROM:<me@me>
RCPT TO:<you1@you>
DATA
<!DOCTYPE html>
<html>
  <head>
    <meta charset=3D"UTF-8">
    <title>My page</title>
  </head>
  <body>
    <div>My photos</div><div>My blog</div>
  </body>
</html>
.
QUIT
`}

		expectedHeaders := map[string]string{
			"From":                      "me@me",
			"To":                        "you1@you",
			"Subject":                   "Up?",
			"Date":                      "Mon, 01 Jan 0001 00:00:00 +0000",
			"Content-Transfer-Encoding": "quoted-printable",
			"Content-Type":              "text/html; charset=UTF-8",
			"Mime-Version":              "1.0",
			"X-Cozy":                    "cozy.example.com",
		}

		mailBody := `<!DOCTYPE html>
<html>
  <head>
    <meta charset="UTF-8">
    <title>My page</title>
  </head>
  <body>
    <div>My photos</div><div>My blog</div>
  </body>
</html>
`

		mailServer(t, serverString, clientStrings, expectedHeaders, func(host string, port int) error {
			msg := &mail.Options{
				From: &mail.Address{Email: "me@me"},
				To: []*mail.Address{
					{Email: "you1@you"},
				},
				Date:    &time.Time{},
				Subject: "Up?",
				Dialer: &gomail.DialerOptions{
					Host:       host,
					Port:       port,
					DisableTLS: true,
				},
				Parts: []*mail.Part{
					{Body: mailBody, Type: "text/html"},
				},
				Locale: "en",
			}
			j := &job.Job{JobID: "1", Domain: "cozy.example.com"}
			ctx, cancel := job.NewTaskContext("0", j, nil)
			defer cancel()
			return sendMail(ctx, msg, "cozy.example.com")
		})
	})

	t.Run("with missing subject", func(t *testing.T) {
		msg := &mail.Options{
			From:   &mail.Address{Email: "me@me"},
			To:     []*mail.Address{{Email: "you@you"}},
			Locale: "en",
		}
		j := &job.Job{JobID: "1", Domain: "cozy.example.com"}
		ctx, cancel := job.NewTaskContext("0", j, nil)
		defer cancel()
		err := sendMail(ctx, msg, "cozy.example.com")
		if assert.Error(t, err) {
			assert.Equal(t, "Missing mail subject", err.Error())
		}
	})

	t.Run("with bad body type", func(t *testing.T) {
		msg := &mail.Options{
			From:    &mail.Address{Email: "me@me"},
			To:      []*mail.Address{{Email: "you@you"}},
			Subject: "Up?",
			Parts: []*mail.Part{
				{
					Type: "text/qsdqsd",
					Body: "foo",
				},
			},
			Locale: "en",
		}
		j := &job.Job{JobID: "1", Domain: "cozy.example.com"}
		ctx, cancel := job.NewTaskContext("0", j, nil)
		defer cancel()
		err := sendMail(ctx, msg, "cozy.example.com")
		if assert.Error(t, err) {
			assert.Equal(t, "Unknown body content-type text/qsdqsd", err.Error())
		}
	})

	t.Run("send with NoReply", func(t *testing.T) {
		sendMail = func(_ *job.TaskContext, opts *mail.Options, domain string) error {
			assert.NotNil(t, opts.From)
			assert.NotNil(t, opts.To)
			assert.Len(t, opts.To, 1)
			assert.Equal(t, "me@me", opts.To[0].Email)
			assert.Equal(t, "noreply@"+inst.Domain, opts.From.Email)
			assert.Equal(t, inst.Domain, domain)
			return errors.New("yes")
		}
		defer func() {
			sendMail = doSendMail
		}()
		msg, _ := job.NewMessage(mail.Options{
			Mode:    "noreply",
			Subject: "Up?",
			Parts: []*mail.Part{
				{
					Type: "text/plain",
					Body: "foo",
				},
			},
			Locale: "en",
		})
		j := job.NewJob(inst, &job.JobRequest{
			Message:    msg,
			WorkerType: "sendmail",
		})
		ctx, cancel := job.NewTaskContext("123", j, inst)
		defer cancel()
		err := SendMail(ctx)
		if assert.Error(t, err) {
			assert.Equal(t, "yes", err.Error())
		}
	})

	t.Run("send with From", func(t *testing.T) {
		sendMail = func(_ *job.TaskContext, opts *mail.Options, domain string) error {
			assert.NotNil(t, opts.From)
			assert.NotNil(t, opts.To)
			assert.Len(t, opts.To, 1)
			assert.Equal(t, "you@you", opts.To[0].Email)
			assert.Equal(t, "noreply@"+inst.Domain, opts.From.Email)
			assert.Equal(t, "me@me", opts.ReplyTo.Email)
			assert.Equal(t, inst.Domain, domain)
			return errors.New("yes")
		}
		defer func() {
			sendMail = doSendMail
		}()
		msg, _ := job.NewMessage(mail.Options{
			Mode:    "from",
			Subject: "Up?",
			To:      []*mail.Address{{Email: "you@you"}},
			Parts: []*mail.Part{
				{
					Type: "text/plain",
					Body: "foo",
				},
			},
			Locale: "en",
		})
		j := job.NewJob(inst, &job.JobRequest{
			Message:    msg,
			WorkerType: "sendmail",
		})
		ctx, cancel := job.NewTaskContext("123", j, inst)
		defer cancel()
		err := SendMail(ctx)
		if assert.Error(t, err) {
			assert.Equal(t, "yes", err.Error())
		}
	})

	t.Run("send campaign email", func(t *testing.T) {
		sendMail = func(_ *job.TaskContext, opts *mail.Options, domain string) error {
			assert.NotNil(t, opts.From)
			assert.NotNil(t, opts.To)
			assert.Len(t, opts.To, 1)
			assert.Equal(t, "me@me", opts.To[0].Email)
			assert.Equal(t, "noreply@"+inst.Domain, opts.From.Email)
			assert.Equal(t, inst.Domain, domain)
			return errors.New("yes")
		}
		defer func() {
			sendMail = doSendMail
		}()
		msg, _ := job.NewMessage(mail.Options{
			Mode:    mail.ModeCampaign,
			Subject: "Awesome content",
			Parts: []*mail.Part{
				{
					Type: "text/plain",
					Body: "foo",
				},
			},
			Locale: "en",
		})
		j := job.NewJob(inst, &job.JobRequest{
			Message:    msg,
			WorkerType: "sendmail",
		})
		ctx, cancel := job.NewTaskContext("123", j, inst)
		defer cancel()
		err := SendMail(ctx)
		if assert.Error(t, err) {
			assert.Equal(t, "yes", err.Error())
		}
	})
}

func mailServer(t *testing.T, serverString string, clientStrings []string, expectedHeader map[string]string, send func(string, int) error) {
	serverString = strings.Join(strings.Split(serverString, "\n"), "\r\n")
	for i, s := range clientStrings {
		clientStrings[i] = strings.Join(strings.Split(s, "\n"), "\r\n")
	}

	var cmdbuf bytes.Buffer
	bcmdbuf := bufio.NewWriter(&cmdbuf)
	headers := make(map[string]string)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Unable to to create listener: %v", err)
	}
	defer l.Close()

	// prevent data race on bcmdbuf
	done := make(chan struct{})
	go func(data []string) {
		defer close(done)

		conn, err := l.Accept()
		if err != nil {
			t.Errorf("Accept error: %v", err)
			return
		}
		defer conn.Close()

		tc := textproto.NewConn(conn)
		readdata := false
		readhead := false
		for i := 0; i < len(data) && data[i] != ""; i++ {
			_ = tc.PrintfLine("%s", data[i])
			for len(data[i]) >= 4 && data[i][3] == '-' {
				i++
				_ = tc.PrintfLine("%s", data[i])
			}
			if data[i] == "221 Goodbye" {
				return
			}
			read := false
			for !read || data[i] == "354 Go ahead" {
				msg, err := tc.ReadLine()
				if readdata && msg != "." {
					if msg == "" {
						readhead = true
						read = true
						continue
					}
					// skip multipart --boundaries
					if readhead &&
						(len(msg) <= 1 || msg[0] != '-' || msg[1] != '-') {
						_, _ = bcmdbuf.Write([]byte(msg + "\r\n"))
					} else {
						parts := strings.SplitN(msg, ": ", 2)
						if len(parts) == 2 {
							headers[parts[0]] = parts[1]
						}
					}
				} else {
					if msg == "." {
						readdata = false
					}
					if msg == "DATA" {
						readdata = true
					}
					_, _ = bcmdbuf.Write([]byte(msg + "\r\n"))
					read = true
				}
				if err != nil {
					t.Errorf("Read error: %v", err)
					return
				}
				if data[i] == "354 Go ahead" && msg == "." {
					break
				}
			}
		}
	}(strings.Split(serverString, "\r\n"))

	host, port, _ := net.SplitHostPort(l.Addr().String())
	portI, _ := strconv.Atoi(port)
	if err := send(host, portI); err != nil {
		t.Errorf("%v", err)
	}

	<-done
	bcmdbuf.Flush()
	actualcmds := cmdbuf.String()
	for _, s := range clientStrings {
		assert.Contains(t, actualcmds, s)
	}
	assert.EqualValues(t, expectedHeader, headers)
}

func TestComposeMailChecksRecipients(t *testing.T) {
	oldHooks := logrus.StandardLogger().ReplaceHooks(make(logrus.LevelHooks))
	t.Cleanup(func() { logrus.StandardLogger().ReplaceHooks(oldHooks) })
	logs := logtest.NewGlobal()
	ctx, cancel := job.NewTaskContext("0", &job.Job{JobID: "1", Domain: "cozy.localhost"}, nil)
	defer cancel()

	compose := func(to ...*mail.Address) (*gomail.Message, error) {
		return composeMail(ctx, &mail.Options{
			Mode:    mail.ModeFromStack,
			Subject: "o",
			From:    &mail.Address{Email: "noreply@cozy.localhost"},
			To:      to,
			Parts:   []*mail.Part{{Type: "text/plain", Body: "x"}},
		}, "cozy.localhost")
	}
	// send returns the recipients of the envelope, as gomail parses the To
	// header again to find them.
	send := func(m *gomail.Message) (envelope []string) {
		var buf bytes.Buffer
		require.NoError(t, gomail.Send(gomail.SendFunc(func(_ string, to []string, msg io.WriterTo) error {
			envelope = to
			_, err := msg.WriteTo(&buf)
			return err
		}), m))
		// No line of the message is over 998 octets (RFC 5322 §2.1.1).
		for _, line := range strings.Split(buf.String(), "\r\n") {
			assert.LessOrEqual(t, len(line), 998)
		}
		return envelope
	}

	const bob = "bob@example.com"
	long := strings.Repeat("a", 2000)
	local64 := strings.Repeat("a", 64) + "@example.com"
	addr254 := "b@" + strings.Repeat("a", 248) + ".com"
	require.Len(t, addr254, 254)
	for _, tc := range []struct{ email, name, header, envelope string }{
		{`"Alice" <alice@example.com>`, "Bob", `"Alice" <alice@example.com>`, "alice@example.com"},
		{bob, "Bob", `"Bob" <bob@example.com>`, bob},
		{" " + bob + "\n", "", bob, bob},
		{bob, "", bob, bob},
		{bob, `B "o" b`, `"B \"o\" b" <bob@example.com>`, bob},
		{bob, `Bob \ B`, `"Bob \\ B" <bob@example.com>`, bob},
		{bob, "Dupont, Bob", `"Dupont, Bob" <bob@example.com>`, bob},
		{bob, "Élodie", "=?UTF-8?q?=C3=89lodie?= <bob@example.com>", bob},
		{bob, `Élodie \ Bob`, "=?UTF-8?b?w4lsb2RpZSBcIEJvYg==?= <bob@example.com>", bob},
		{local64, "Bob", `"Bob" <` + local64 + ">", local64},
		{addr254, "Bob", `"Bob" <` + addr254 + ">", addr254},
		{bob, strings.Repeat("ab ", 700), `"` + strings.Repeat("ab ", 700) + `" <bob@example.com>`, bob},
		{bob, long[:898], `"` + long[:898] + `" <bob@example.com>`, bob},
		// A name that gomail cannot fold, as it folds only at spaces, is dropped.
		{bob, long[:899], bob, bob},
		{`"` + long + `" <bob@example.com>`, "", bob, bob},
		{bob, strings.Repeat("ab\t", 700), bob, bob},
	} {
		m, err := compose(&mail.Address{Email: tc.email, Name: tc.name})
		require.NoError(t, err, tc.email)
		assert.Equal(t, []string{tc.header}, m.GetHeader("To"))
		assert.Equal(t, []string{tc.envelope}, send(m))
	}
	assert.Empty(t, logs.AllEntries())

	for _, bad := range []struct{ email, name, reason string }{
		{`"" <b@` + strings.Repeat("-", 1000) + `example.com>`, "", "too long"},
		{"b@" + strings.Repeat("a", 249) + ".com", "", "too long"},
		{strings.Repeat("a", 65) + "@example.com", "", "too long"},
		{"Dupont, Jean <j@example.com>", "", "cannot be parsed"},
		{"not an address", "", "cannot be parsed"},
		{`"john doe"@example.com`, "", "quoted local part"},
		{"andré@example.com", "", "not in ASCII"},
		{"andré@example.com", "André", "not in ASCII"},
		{"bob@exämple.com", "", "not in ASCII"},
		{"bob@exämple.com", "Bob", "not in ASCII"},
	} {
		invalid := &mail.Address{Email: bad.email, Name: bad.name}
		ok1, ok2 := &mail.Address{Email: "ok1@example.com"}, &mail.Address{Email: "ok2@example.com"}

		// Alone, it fails the mail.
		_, err := compose(invalid, invalid)
		assert.EqualError(t, err, "Invalid mail recipient #1: "+bad.reason, bad.email)
		assert.Empty(t, logs.AllEntries())

		// With others, it is skipped, and logged once for the mail. The
		// recipient is neither in the error nor in the log.
		for _, tc := range []struct {
			to  []*mail.Address
			log string
		}{
			{[]*mail.Address{ok1, invalid, ok2}, "1 of 3 mail recipients skipped: Invalid mail recipient #1: "},
			{[]*mail.Address{invalid, ok1, ok2}, "1 of 3 mail recipients skipped: Invalid mail recipient #0: "},
			{[]*mail.Address{invalid, ok1, invalid, ok2}, "2 of 4 mail recipients skipped: Invalid mail recipient #2: "},
		} {
			m, err := compose(tc.to...)
			require.NoError(t, err, bad.email)
			assert.Equal(t, []string{"ok1@example.com", "ok2@example.com"}, send(m))
			if assert.Len(t, logs.AllEntries(), 1) {
				assert.Equal(t, tc.log+bad.reason, logs.LastEntry().Message)
			}
			logs.Reset()
		}
	}
}
