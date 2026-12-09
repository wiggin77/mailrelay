package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/smtp"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"

	log "github.com/phires/go-guerrilla/log"
	"github.com/sirupsen/logrus"
)

const (
	DefaultSMTPPort        = 465
	DefaultMaxEmailSize    = 83886080 // 80 MB (80 * 1024 * 1024)
	DefaultLocalListenIP   = "0.0.0.0"
	DefaultLocalListenPort = 2525
	DefaultTimeoutSecs     = 300 // 5 minutes
	DefaultSMTPTimeoutSecs = 60
	MaxTimeoutSecs         = 3600
	MinEmailSizeBytes      = 1024
)

// Logger is the global logger.
var Logger log.Logger

// AllowedSendersFilter holds the global list of allowed sender IPs.
var AllowedSendersFilter = allowAllSenders()

type mailRelayConfig struct {
	SMTPServer        string   `json:"smtp_server"`
	SMTPPort          int      `json:"smtp_port"`
	SMTPStartTLS      bool     `json:"smtp_starttls"`
	SMTPLoginAuthType bool     `json:"smtp_login_auth_type"`
	SMTPUsername      string   `json:"smtp_username"`
	SMTPPassword      string   `json:"smtp_password"`
	SMTPHelo          string   `json:"smtp_helo"`
	SkipCertVerify    bool     `json:"smtp_skip_cert_verify"`
	MaxEmailSize      int64    `json:"smtp_max_email_size"`
	LocalListenIP     string   `json:"local_listen_ip"`
	LocalListenPort   int      `json:"local_listen_port"`
	AllowedHosts      []string `json:"allowed_hosts"`
	AllowedSenders    string   `json:"allowed_senders"`
	TimeoutSecs       int      `json:"timeout_secs"`
	SMTPTimeoutSecs   int      `json:"smtp_timeout_secs"`
	LogLevel          string   `json:"log_level"`
}

func main() {
	err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	os.Exit(0)
}

func run() error {
	configFile, test, testsender, testrcpt, checkIP, ipToCheck, verbose := parseFlags()

	appConfig, err := loadConfig(configFile)
	if err != nil {
		flag.Usage()
		return fmt.Errorf("loading config: %w", err)
	}

	if err := setupIPFilter(appConfig); err != nil {
		return err
	}

	if err := setupLogger(verbose, appConfig.LogLevel); err != nil {
		return err
	}

	if checkIP {
		return runIPCheck(os.Stdout, ipToCheck)
	}

	if err := Start(appConfig, verbose); err != nil {
		flag.Usage()
		return fmt.Errorf("starting server: %w", err)
	}

	if test {
		return runTest(testsender, testrcpt, appConfig.LocalListenPort)
	}

	return waitForSignal()
}

func parseFlags() (string, bool, string, string, bool, string, bool) {
	var configFile string
	var test bool
	var testsender string
	var testrcpt string
	var checkIP bool
	var ipToCheck string
	var verbose bool

	flag.StringVar(&configFile, "config", "/etc/mailrelay.json", "specifies JSON config file")
	flag.BoolVar(&test, "test", false, "sends a test message to SMTP server")
	flag.StringVar(&testsender, "sender", "", "used with 'test' to specify sender email address")
	flag.StringVar(&testrcpt, "rcpt", "", "used with 'test' to specify recipient email address")
	flag.BoolVar(&verbose, "verbose", false, "verbose output")
	flag.BoolVar(&checkIP, "checkIP", false, "checks a provided IP address to see if it would be allowed")
	flag.StringVar(&ipToCheck, "ip", "", "used with 'checkIP' to specify IP address to test")
	flag.Parse()

	return configFile, test, testsender, testrcpt, checkIP, ipToCheck, verbose
}

func setupIPFilter(appConfig *mailRelayConfig) error {
	if appConfig.AllowedSenders == "*" {
		AllowedSendersFilter = allowAllSenders()
		return nil
	}

	file, err := os.Open(appConfig.AllowedSenders)
	if err != nil {
		return fmt.Errorf("failed opening file: %w", err)
	}
	defer file.Close()

	filter, err := readSenderFilter(file)
	if err != nil {
		return fmt.Errorf("reading allowed_senders file %s: %w", appConfig.AllowedSenders, err)
	}
	AllowedSendersFilter = filter
	return nil
}

func setupLogger(verbose bool, logLevel string) error {
	if verbose {
		logLevel = "debug"
	}

	var err error
	Logger, err = log.GetLogger("stdout", logLevel)
	if err != nil {
		return fmt.Errorf("creating logger: %w", err)
	}
	// go-guerrilla's servers fetch their logger by the level's canonical name ("warning" for "warn").
	canonical, err := log.GetLogger("stdout", Logger.GetLevel())
	if err != nil {
		return fmt.Errorf("creating logger: %w", err)
	}
	stripCarriageReturns(Logger)
	stripCarriageReturns(canonical)
	return nil
}

var crStripped sync.Map

// stripCarriageReturns removes CRs from log messages. go-guerrilla logs SMTP replies with their CRLF
// endings, and on a terminal the CR moves the cursor back so logrus's padding overwrites the reply.
func stripCarriageReturns(l log.Logger) {
	hl, ok := l.(*log.HookedLogger)
	if !ok {
		return
	}
	if _, done := crStripped.LoadOrStore(hl, true); !done {
		// HookedLogger.AddHook adds to logrus's standard logger, not to this one.
		hl.Logger.AddHook(crStripper{})
	}
}

type crStripper struct{}

func (crStripper) Levels() []logrus.Level { return logrus.AllLevels }

func (crStripper) Fire(e *logrus.Entry) error {
	e.Message = strings.ReplaceAll(e.Message, "\r", "")
	return nil
}

func runTest(testsender, testrcpt string, port int) error {
	err := sendTest(testsender, testrcpt, port)
	if err != nil {
		return fmt.Errorf("sending test message: %w", err)
	}
	return nil
}

func runIPCheck(w io.Writer, ipToCheck string) error {
	if ipToCheck == "" {
		return errors.New("IP address to check is required when `checkIP` flag is used. " +
			"Provide an IP address using the `-ip` flag")
	}

	result := ""
	if AllowedSendersFilter.Blocked(ipToCheck) {
		result = "NOT "
	}
	fmt.Fprintf(w, "IP address %s is %sallowed to send email\n", ipToCheck, result)
	return nil
}

func waitForSignal() error {
	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	<-c
	return nil
}

func loadConfig(path string) (*mailRelayConfig, error) {
	var cfg mailRelayConfig
	configDefaults(&cfg)

	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	parser := json.NewDecoder(file)
	if err := parser.Decode(&cfg); err != nil {
		return nil, err
	}

	if err := validateConfig(&cfg); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	return &cfg, nil
}

func configDefaults(config *mailRelayConfig) {
	config.SMTPPort = DefaultSMTPPort
	config.SMTPStartTLS = false
	config.SMTPLoginAuthType = false
	config.MaxEmailSize = DefaultMaxEmailSize
	config.SkipCertVerify = false
	config.LocalListenIP = DefaultLocalListenIP
	config.LocalListenPort = DefaultLocalListenPort
	config.AllowedHosts = []string{"*"}
	config.AllowedSenders = "*"
	config.TimeoutSecs = DefaultTimeoutSecs
	config.SMTPTimeoutSecs = DefaultSMTPTimeoutSecs
	config.LogLevel = "info"
}

// validateConfig validates the configuration values.
func validateConfig(config *mailRelayConfig) error {
	if config.SMTPServer == "" {
		return errors.New("smtp_server is required")
	}

	if config.SMTPPort < 1 || config.SMTPPort > 65535 {
		return errors.New("smtp_port must be between 1 and 65535")
	}

	if config.LocalListenPort < 1 || config.LocalListenPort > 65535 {
		return errors.New("local_listen_port must be between 1 and 65535")
	}

	if config.MaxEmailSize < MinEmailSizeBytes {
		return errors.New("smtp_max_email_size must be at least 1024 bytes")
	}

	if config.TimeoutSecs < 1 || config.TimeoutSecs > MaxTimeoutSecs {
		return errors.New("timeout_secs must be between 1 and 3600 seconds")
	}

	if config.SMTPTimeoutSecs < 1 || config.SMTPTimeoutSecs > MaxTimeoutSecs {
		return errors.New("smtp_timeout_secs must be between 1 and 3600 seconds")
	}

	return nil
}

// sendTest sends a test message to the SMTP server specified in mailrelay.json.
func sendTest(sender string, rcpt string, port int) error {
	conn, err := smtp.Dial(fmt.Sprintf("localhost:%d", port))
	if err != nil {
		return err
	}

	if err := conn.Mail(sender); err != nil {
		return err
	}
	if err := conn.Rcpt(rcpt); err != nil {
		return err
	}

	if err := writeBody(conn, sender); err != nil {
		return err
	}
	return conn.Quit()
}

func writeBody(conn *smtp.Client, sender string) error {
	wc, err := conn.Data()
	if err != nil {
		return err
	}
	body := fmt.Sprintf("From: %s\nSubject: Test message\n\nThis is a test email from mailrelay.\n", sender)
	if _, err := io.WriteString(wc, body); err != nil {
		_ = wc.Close()
		return err
	}
	// The server's verdict on the message is the reply read by Close.
	return wc.Close()
}
