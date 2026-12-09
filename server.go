package main

import (
	"errors"
	"fmt"
	"net/textproto"
	"time"

	guerrilla "github.com/phires/go-guerrilla"
	"github.com/phires/go-guerrilla/backends"
	"github.com/phires/go-guerrilla/log"
	"github.com/phires/go-guerrilla/mail"
)

const (
	saveWorkersSize = 3

	gwSaveTimeoutKey         = "gw_save_timeout"
	gwValidateRcptTimeoutKey = "gw_val_rcpt_timeout"
	// go-guerrilla's own save timeout replies with a permanent 554 while the relay carries on, so it
	// must not fire before sendMail gives up with a 451. Its timer starts when the task is queued,
	// and with saveWorkersSize tasks queued a task can wait out one full relay attempt on a busy
	// worker before its own attempt begins, so the timeout covers two attempts.
	saveTimeoutAttempts = 2
	saveTimeoutMargin   = 10 * time.Second

	replySenderNotAllowed = "550 5.7.1 Error: sender IP not allowed to relay"
	replyUpstreamRejected = "554 5.0.0 Error: upstream server rejected the message"
	replyUpstreamFailed   = "451 4.4.0 Error: relay to upstream server failed"
)

// go-guerrilla appends this to its own "550 5.1.1 User unknown" recipient reply.
var errRcptSenderNotAllowed = errors.New("(sender IP not allowed to relay)")

// Start starts the server.
func Start(appConfig *mailRelayConfig, verbose bool) error {
	return newDaemon(appConfig, verbose).Start()
}

func newDaemon(appConfig *mailRelayConfig, verbose bool) *guerrilla.Daemon {
	listen := fmt.Sprintf("%s:%d", appConfig.LocalListenIP, appConfig.LocalListenPort)

	logLevel := appConfig.LogLevel
	if verbose {
		logLevel = "debug"
	}

	cfg := &guerrilla.AppConfig{
		LogFile:      log.OutputStdout.String(),
		AllowedHosts: appConfig.AllowedHosts,
		LogLevel:     logLevel,
	}
	sc := guerrilla.ServerConfig{
		ListenInterface: listen,
		IsEnabled:       true,
		MaxSize:         appConfig.MaxEmailSize,
		Timeout:         appConfig.TimeoutSecs,
	}
	cfg.Servers = append(cfg.Servers, sc)

	bcfg := backends.BackendConfig{
		"save_workers_size":     saveWorkersSize,
		"save_process":          "HeadersParser|Header|Hasher|Debugger|MailRelay",
		"log_received_mails":    true,
		"smtp_username":         appConfig.SMTPUsername,
		"smtp_password":         appConfig.SMTPPassword,
		"smtp_server":           appConfig.SMTPServer,
		"smtp_port":             appConfig.SMTPPort,
		"smtp_starttls":         appConfig.SMTPStartTLS,
		"smtp_login_auth_type":  appConfig.SMTPLoginAuthType,
		"smtp_skip_cert_verify": appConfig.SkipCertVerify,
		"smtp_helo":             appConfig.SMTPHelo,
		"smtp_timeout_secs":     appConfig.SMTPTimeoutSecs,
		gwSaveTimeoutKey:        gatewaySaveTimeout(appConfig.SMTPTimeoutSecs).String(),
	}
	if AllowedSendersFilter.restrict {
		bcfg["validate_process"] = "SenderFilter"
		// Recipient checks wait in the same queue as saves, so a busy relay must not time them out
		// (go-guerrilla answers a timed-out check with a permanent 550).
		bcfg[gwValidateRcptTimeoutKey] = bcfg[gwSaveTimeoutKey]
	}
	cfg.BackendConfig = bcfg

	d := &guerrilla.Daemon{Config: cfg}
	d.AddProcessor("MailRelay", mailRelayProcessor)
	d.AddProcessor("SenderFilter", senderFilterProcessor)
	return d
}

type relayConfig struct {
	Server        string `json:"smtp_server"`
	Port          int    `json:"smtp_port"`
	STARTTLS      bool   `json:"smtp_starttls"`
	LoginAuthType bool   `json:"smtp_login_auth_type"`
	Username      string `json:"smtp_username"`
	Password      string `json:"smtp_password"`
	SkipVerify    bool   `json:"smtp_skip_cert_verify"`
	HeloHost      string `json:"smtp_helo"`
	TimeoutSecs   int    `json:"smtp_timeout_secs"`
}

// mailRelayProcessor decorator relays emails to another SMTP server.
var mailRelayProcessor = func() backends.Decorator {
	config := &relayConfig{}
	initFunc := backends.InitializeWith(func(backendConfig backends.BackendConfig) error {
		configType := backends.BaseConfig(&relayConfig{})
		bcfg, err := backends.Svc.ExtractConfig(backendConfig, configType)
		if err != nil {
			return err
		}
		var ok bool
		config, ok = bcfg.(*relayConfig)
		if !ok {
			return fmt.Errorf("failed to cast config to relayConfig")
		}
		return nil
	})
	backends.Svc.AddInitializer(initFunc)

	return func(p backends.Processor) backends.Processor {
		return backends.ProcessWith(
			func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskSaveMail {

					err := sendMail(e, config)
					if err != nil {
						return backends.NewResult(relayFailureReply(err)), err
					}

					return p.Process(e, task)
				}
				return p.Process(e, task)
			},
		)
	}
}

// senderFilterProcessor rejects blocked senders at RCPT TO, before they can send a message.
// sendMail checks again before relaying.
var senderFilterProcessor = func() backends.Decorator {
	return func(p backends.Processor) backends.Processor {
		return backends.ProcessWith(
			func(e *mail.Envelope, task backends.SelectTask) (backends.Result, error) {
				if task == backends.TaskValidateRcpt && AllowedSendersFilter.Blocked(e.RemoteIP) {
					Logger.Info("Remote IP of " + e.RemoteIP + " not allowed to send email.")
					return nil, errRcptSenderNotAllowed
				}
				return p.Process(e, task)
			},
		)
	}
}

// relayFailureReply is sent to the client verbatim, so it must be a complete SMTP reply line.
func relayFailureReply(err error) string {
	if errors.Is(err, errSenderNotAllowed) {
		return replySenderNotAllowed
	}
	var msgErr *messageError
	var smtpErr *textproto.Error
	if errors.As(err, &msgErr) && errors.As(err, &smtpErr) && smtpErr.Code >= 500 {
		return replyUpstreamRejected
	}
	return replyUpstreamFailed
}

func gatewaySaveTimeout(smtpTimeoutSecs int) time.Duration {
	return saveTimeoutAttempts*relayAttemptTimeout(smtpTimeoutSecs) + saveTimeoutMargin
}
