package queueworker

import (
	"fmt"
	"net/mail"
	"strings"
	"time"
)

// Alert rule types.
const (
	AlertNoWorkers        = "no_workers"        // no live worker serves the queue
	AlertLatency          = "latency"           // oldest pending job older than max_latency
	AlertPending          = "pending"           // more than threshold jobs pending
	AlertEstimatedWait    = "estimated_wait"    // a task enqueued now would wait longer than max_wait (estimate)
	AlertWorkerUnhealthy  = "worker_unhealthy"  // a worker serving the queue reports healthy=false (degraded)
	AlertAutoscaleFailure = "autoscale_failure" // the autoscaler failed to provision an instance
)

// Alert delivery providers.
const (
	AlertProviderSMTP     = "smtp"
	AlertProviderSendGrid = "sendgrid"
)

// DefaultAlertRepeatInterval is how often a still-firing alert is re-sent.
const DefaultAlertRepeatInterval = 4 * time.Hour

// DefaultAlertResolveAfter is how long a firing condition must stay clear before the
// alert is resolved. Without it a value hovering around its threshold (the oldest
// pending job being picked up, then the next one crossing the limit) sends a
// firing/resolved pair every few minutes.
const DefaultAlertResolveAfter = 5 * time.Minute

// DefaultWorkerUnhealthyFor is the default `for` of the worker_unhealthy rule: a worker
// reports unhealthy for a few seconds while it stops or restarts its process.
const DefaultWorkerUnhealthyFor = time.Minute

// AlertRule is one alert condition. Global rules (AlertSettings.Rules) apply to every
// queue; a queue's own rules replace the global rule of the same type.
type AlertRule struct {
	Type string `yaml:"type" json:"type"`
	For  string `yaml:"for,omitempty" json:"for,omitempty"` // condition must hold this long before firing (Go duration; default 0, 1m for worker_unhealthy)
	// ResolveAfter is how long the condition must stay clear before a firing alert is
	// resolved (Go duration, default 5m; "0" resolves at once).
	ResolveAfter string `yaml:"resolve_after,omitempty" json:"resolve_after,omitempty"`
	MaxLatency   string `yaml:"max_latency,omitempty" json:"max_latency,omitempty"` // latency
	MaxWait      string `yaml:"max_wait,omitempty" json:"max_wait,omitempty"`       // estimated_wait
	Threshold    int    `yaml:"threshold,omitempty" json:"threshold,omitempty"`     // pending
	WhenIdle     bool   `yaml:"when_idle,omitempty" json:"when_idle,omitempty"`     // no_workers: also fire when nothing is pending
	Disabled     bool   `yaml:"disabled,omitempty" json:"disabled,omitempty"`       // in a queue override: turn this rule type off
	// SubQueues limits a queue's no_workers / latency / pending / estimated_wait rule to the pending jobs of
	// these sub-queues (short names); empty = the whole queue. It is how a queue leaves an
	// idle-only (priority 0) sub-queue, whose backlog is expected, out of its alerts. Only
	// allowed in a queue's own rules.
	SubQueues []string `yaml:"sub_queues,omitempty" json:"sub_queues,omitempty"`
}

// ForDuration returns how long the condition must hold before firing. Unset means 0,
// except for worker_unhealthy (DefaultWorkerUnhealthyFor); "0" always means at once.
func (r AlertRule) ForDuration() time.Duration {
	if r.For == "" {
		if r.Type == AlertWorkerUnhealthy {
			return DefaultWorkerUnhealthyFor
		}
		return 0
	}
	d, _ := time.ParseDuration(r.For)
	return d
}

// ResolveAfterDuration returns how long the condition must stay clear before a firing
// alert is resolved (DefaultAlertResolveAfter when unset, 0 = at once).
func (r AlertRule) ResolveAfterDuration() time.Duration {
	if r.ResolveAfter == "" {
		return DefaultAlertResolveAfter
	}
	d, err := time.ParseDuration(r.ResolveAfter)
	if err != nil || d < 0 {
		return DefaultAlertResolveAfter
	}
	return d
}

// MaxLatencyDuration returns the latency rule threshold (0 when unset).
func (r AlertRule) MaxLatencyDuration() time.Duration {
	d, _ := time.ParseDuration(r.MaxLatency)
	return d
}

// MaxWaitDuration returns the estimated_wait rule threshold (0 when unset).
func (r AlertRule) MaxWaitDuration() time.Duration {
	d, _ := time.ParseDuration(r.MaxWait)
	return d
}

// Validate checks one rule.
func (r AlertRule) Validate() error {
	if r.For != "" {
		if d, err := time.ParseDuration(r.For); err != nil || d < 0 {
			return fmt.Errorf("rule %q: invalid for %q", r.Type, r.For)
		}
	}
	if r.ResolveAfter != "" {
		if d, err := time.ParseDuration(r.ResolveAfter); err != nil || d < 0 {
			return fmt.Errorf("rule %q: invalid resolve_after %q", r.Type, r.ResolveAfter)
		}
	}
	if len(r.SubQueues) > 0 {
		switch r.Type {
		case AlertNoWorkers, AlertLatency, AlertPending, AlertEstimatedWait:
		default:
			return fmt.Errorf("rule %q: sub_queues only applies to no_workers, latency, pending and estimated_wait rules", r.Type)
		}
		for _, sq := range r.SubQueues {
			if strings.TrimSpace(sq) == "" {
				return fmt.Errorf("rule %q: sub_queues cannot contain an empty name", r.Type)
			}
		}
	}
	switch r.Type {
	case AlertNoWorkers, AlertWorkerUnhealthy, AlertAutoscaleFailure:
	case AlertLatency:
		if r.Disabled {
			return nil
		}
		if d, err := time.ParseDuration(r.MaxLatency); err != nil || d <= 0 {
			return fmt.Errorf("rule %q requires a positive max_latency duration (got %q)", r.Type, r.MaxLatency)
		}
	case AlertEstimatedWait:
		if r.Disabled {
			return nil
		}
		if d, err := time.ParseDuration(r.MaxWait); err != nil || d <= 0 {
			return fmt.Errorf("rule %q requires a positive max_wait duration (got %q)", r.Type, r.MaxWait)
		}
	case AlertPending:
		if !r.Disabled && r.Threshold <= 0 {
			return fmt.Errorf("rule %q requires a positive threshold", r.Type)
		}
	default:
		return fmt.Errorf("unknown alert rule type %q", r.Type)
	}
	return nil
}

func validateRules(rules []AlertRule) error {
	seen := map[string]bool{}
	for i, r := range rules {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("rules[%d]: %w", i, err)
		}
		if seen[r.Type] {
			return fmt.Errorf("rules[%d]: duplicate rule type %q", i, r.Type)
		}
		seen[r.Type] = true
	}
	return nil
}

// QueueAlertsConfig is a queue's alert override, authored as an `alerts` block next to
// `deployment` and stored in the deployment JSON (like autoscale).
type QueueAlertsConfig struct {
	Disabled bool        `yaml:"disabled,omitempty" json:"disabled,omitempty"` // mute every alert for this queue
	Rules    []AlertRule `yaml:"rules,omitempty" json:"rules,omitempty"`
}

// Validate checks a queue override.
func (q *QueueAlertsConfig) Validate() error {
	if q == nil {
		return nil
	}
	if err := validateRules(q.Rules); err != nil {
		return fmt.Errorf("alerts.%w", err)
	}
	return nil
}

// ValidateSubQueues checks that every rule's sub_queues names one of the queue's sub-queues
// (short names). Only the YAML loader knows all of them at once; a queue without explicit
// sub-queues has the single sub-queue "default".
func (q *QueueAlertsConfig) ValidateSubQueues(known []string) error {
	if q == nil {
		return nil
	}
	ok := make(map[string]bool, len(known))
	for _, k := range known {
		ok[k] = true
	}
	for i, r := range q.Rules {
		for _, sq := range r.SubQueues {
			if !ok[sq] {
				return fmt.Errorf("alerts.rules[%d]: sub_queues: %q is not a sub-queue of this queue (have %v)", i, sq, known)
			}
		}
	}
	return nil
}

// SMTPSettings configures delivery through an SMTP relay.
type SMTPSettings struct {
	Host     string `yaml:"host" json:"host"`
	Port     int    `yaml:"port,omitempty" json:"port,omitempty"` // default 587 (starttls), 465 (tls), 25 (none)
	Username string `yaml:"username,omitempty" json:"username,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"` // literal, "vault://vault/key", or empty for RUNQY_SMTP_PASSWORD
	TLS      string `yaml:"tls,omitempty" json:"tls,omitempty"`           // "starttls" (default) | "tls" | "none"
}

// SendGridSettings configures delivery through the SendGrid v3 API.
type SendGridSettings struct {
	APIKey string `yaml:"api_key,omitempty" json:"api_key,omitempty"` // literal, "vault://vault/key", or empty for RUNQY_SENDGRID_API_KEY
}

// AlertSettings is the global alerting configuration: where notifications go and the
// default rules for every queue. It is authored as a top-level `alerts` block in a queue
// YAML file (applied on load/reload) or edited from the dashboard; both write the same
// stored settings.
type AlertSettings struct {
	Enabled        bool              `yaml:"enabled" json:"enabled"`
	Provider       string            `yaml:"provider" json:"provider"` // smtp | sendgrid
	From           string            `yaml:"from" json:"from"`
	Recipients     []string          `yaml:"recipients" json:"recipients"`
	SMTP           *SMTPSettings     `yaml:"smtp,omitempty" json:"smtp,omitempty"`
	SendGrid       *SendGridSettings `yaml:"sendgrid,omitempty" json:"sendgrid,omitempty"`
	Rules          []AlertRule       `yaml:"rules,omitempty" json:"rules,omitempty"`
	RepeatInterval string            `yaml:"repeat_interval,omitempty" json:"repeat_interval,omitempty"` // default 4h; "0" = notify once
	SendResolved   *bool             `yaml:"send_resolved,omitempty" json:"send_resolved,omitempty"`     // default true
}

// RepeatIntervalOrDefault returns how often a still-firing alert is re-sent (0 = never).
func (s *AlertSettings) RepeatIntervalOrDefault() time.Duration {
	if s == nil || s.RepeatInterval == "" {
		return DefaultAlertRepeatInterval
	}
	d, err := time.ParseDuration(s.RepeatInterval)
	if err != nil || d < 0 {
		return DefaultAlertRepeatInterval
	}
	return d
}

// SendResolvedOrDefault reports whether resolution notifications are sent (default true).
func (s *AlertSettings) SendResolvedOrDefault() bool {
	return s == nil || s.SendResolved == nil || *s.SendResolved
}

// Validate checks the settings. A disabled configuration is only checked structurally
// (rules), so it can be saved half-filled.
func (s *AlertSettings) Validate() error {
	if s == nil {
		return nil
	}
	if err := validateRules(s.Rules); err != nil {
		return fmt.Errorf("alerts.%w", err)
	}
	for i, r := range s.Rules {
		// Global rules apply to every queue, and sub-queue names differ from one to the next.
		if len(r.SubQueues) > 0 {
			return fmt.Errorf("alerts.rules[%d]: sub_queues is only allowed in a queue's own alerts block", i)
		}
	}
	if s.RepeatInterval != "" {
		if d, err := time.ParseDuration(s.RepeatInterval); err != nil || d < 0 {
			return fmt.Errorf("alerts.repeat_interval %q is not a valid duration", s.RepeatInterval)
		}
	}
	for _, r := range s.Recipients {
		if _, err := mail.ParseAddress(r); err != nil {
			return fmt.Errorf("alerts.recipients: invalid address %q", r)
		}
	}
	if s.From != "" {
		if _, err := mail.ParseAddress(s.From); err != nil {
			return fmt.Errorf("alerts.from: invalid address %q", s.From)
		}
	}
	if s.SMTP != nil {
		switch s.SMTP.TLS {
		case "", "starttls", "tls", "none":
		default:
			return fmt.Errorf("alerts.smtp.tls must be starttls, tls or none (got %q)", s.SMTP.TLS)
		}
		if s.SMTP.Port < 0 || s.SMTP.Port > 65535 {
			return fmt.Errorf("alerts.smtp.port %d is out of range", s.SMTP.Port)
		}
	}
	if !s.Enabled {
		return nil
	}
	if len(s.Recipients) == 0 {
		return fmt.Errorf("alerts.recipients: at least one recipient is required when alerts are enabled")
	}
	if s.From == "" {
		return fmt.Errorf("alerts.from is required when alerts are enabled")
	}
	switch s.Provider {
	case AlertProviderSMTP:
		if s.SMTP == nil || strings.TrimSpace(s.SMTP.Host) == "" {
			return fmt.Errorf("alerts.smtp.host is required for provider smtp")
		}
	case AlertProviderSendGrid:
	default:
		return fmt.Errorf("alerts.provider must be %q or %q (got %q)", AlertProviderSMTP, AlertProviderSendGrid, s.Provider)
	}
	return nil
}

// EffectiveAlertRules merges global rules with a queue override: a queue rule replaces
// the global rule of the same type, a disabled queue rule removes it, and a disabled
// queue override mutes everything.
func EffectiveAlertRules(global []AlertRule, q *QueueAlertsConfig) []AlertRule {
	if q != nil && q.Disabled {
		return nil
	}
	byType := map[string]AlertRule{}
	var order []string
	for _, r := range global {
		if _, ok := byType[r.Type]; !ok {
			order = append(order, r.Type)
		}
		byType[r.Type] = r
	}
	if q != nil {
		for _, r := range q.Rules {
			if _, ok := byType[r.Type]; !ok {
				order = append(order, r.Type)
			}
			byType[r.Type] = r
		}
	}
	out := make([]AlertRule, 0, len(order))
	for _, t := range order {
		if r := byType[t]; !r.Disabled {
			out = append(out, r)
		}
	}
	return out
}

// GlobalAlertSettings returns the global `alerts` block of the loaded YAML files, or nil
// when none defines one. Defining it in more than one file is an error.
func GlobalAlertSettings(files []*QueueWorkersYAML) (*AlertSettings, error) {
	var found *AlertSettings
	count := 0
	for _, f := range files {
		if f != nil && f.Alerts != nil {
			found = f.Alerts
			count++
		}
	}
	if count > 1 {
		return nil, fmt.Errorf("the global alerts block is defined in %d YAML files; define it in only one", count)
	}
	return found, nil
}
