package observe

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// MetricNames is every metric family this package defines (the alert file may
// reference only these).
var MetricNames = []string{
	"mc_webhook_requests_total", "mc_webhook_duration_seconds", "mc_dead_letters_total",
	"mc_dispatcher_lag_seconds", "mc_step_outcomes_total", "mc_send_api_messages_total",
	"mc_delivery_uncertain_total", "mc_meta_calls_total", "mc_meta_app_usage_percent",
	"mc_account_paused", "mc_token_expires_seconds", "mc_account_resubscribed_total",
	"mc_messages_sent_today",
}

// messageSteps are the steps that send a message (the same set as the queue
// view and the inbox guard); the follow and delivery checks are reads.
var messageSteps = map[string]bool{"public_reply": true, "greeting": true, "follow_ask": true, "link": true}

// Metrics holds every collector on its own registry. Every method is safe on
// a nil *Metrics, so a component can take one as an optional dependency.
type Metrics struct {
	reg          *prometheus.Registry
	webhookReqs  *prometheus.CounterVec
	webhookDur   prometheus.Histogram
	deadLetters  prometheus.Counter
	lag          prometheus.Gauge
	stepOutcomes *prometheus.CounterVec
	sendMessages prometheus.Counter
	uncertain    prometheus.Counter
	metaCalls    *prometheus.CounterVec
	appUsage     prometheus.Gauge
	paused       *prometheus.GaugeVec
	tokenExpires *prometheus.GaugeVec
	resubscribed prometheus.Counter
	sentToday    *prometheus.GaugeVec
}

// New builds the metrics on a dedicated registry.
func New() *Metrics {
	m := &Metrics{
		reg:          prometheus.NewRegistry(),
		webhookReqs:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "mc_webhook_requests_total", Help: "Webhook POSTs by HTTP status code."}, []string{"code"}),
		webhookDur:   prometheus.NewHistogram(prometheus.HistogramOpts{Name: "mc_webhook_duration_seconds", Help: "Webhook handling time.", Buckets: prometheus.DefBuckets}),
		deadLetters:  prometheus.NewCounter(prometheus.CounterOpts{Name: "mc_dead_letters_total", Help: "Webhook entries stored as dead letters."}),
		lag:          prometheus.NewGauge(prometheus.GaugeOpts{Name: "mc_dispatcher_lag_seconds", Help: "Oldest due Queued run: now - max(due_at, next_slot)."}),
		stepOutcomes: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "mc_step_outcomes_total", Help: "Step outcomes."}, []string{"step", "outcome"}),
		sendMessages: prometheus.NewCounter(prometheus.CounterOpts{Name: "mc_send_api_messages_total", Help: "Messages sent (public_reply, greeting, follow_ask, link calls that reached Meta)."}),
		uncertain:    prometheus.NewCounter(prometheus.CounterOpts{Name: "mc_delivery_uncertain_total", Help: "Sends whose delivery is uncertain."}),
		metaCalls:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "mc_meta_calls_total", Help: "Meta calls by kind and HTTP status (0: no response)."}, []string{"kind", "status"}),
		appUsage:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "mc_meta_app_usage_percent", Help: "Largest X-App-Usage figure last seen."}),
		paused:       prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "mc_account_paused", Help: "1 while the account is paused."}, []string{"account_id", "reason"}),
		tokenExpires: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "mc_token_expires_seconds", Help: "Seconds until the account's token expires."}, []string{"account_id"}),
		resubscribed: prometheus.NewCounter(prometheus.CounterOpts{Name: "mc_account_resubscribed_total", Help: "Webhook subscriptions the hourly check had to restore."}),
		sentToday:    prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "mc_messages_sent_today", Help: "Messages sent since UTC midnight (inbox guard)."}, []string{"account_id"}),
	}
	m.reg.MustRegister(m.webhookReqs, m.webhookDur, m.deadLetters, m.lag, m.stepOutcomes, m.sendMessages,
		m.uncertain, m.metaCalls, m.appUsage, m.paused, m.tokenExpires, m.resubscribed, m.sentToday)
	return m
}

// Handler serves the registry (GET /metrics on the admin listener).
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

// WebhookRequest records one webhook POST.
func (m *Metrics) WebhookRequest(code int, d time.Duration) {
	if m == nil {
		return
	}
	m.webhookReqs.WithLabelValues(strconv.Itoa(code)).Inc()
	m.webhookDur.Observe(d.Seconds())
}

// DeadLetter records one dead-lettered entry.
func (m *Metrics) DeadLetter() {
	if m != nil {
		m.deadLetters.Inc()
	}
}

// Resubscribed records a restored webhook subscription.
func (m *Metrics) Resubscribed() {
	if m != nil {
		m.resubscribed.Inc()
	}
}

// StepOutcome records a step's applied outcome (Next, Done, Uncertain ...).
// A message step whose call reached Meta counts as a Send API message;
// Uncertain and Check are the delivery-uncertain ones.
func (m *Metrics) StepOutcome(step, outcome string) {
	if m == nil {
		return
	}
	m.stepOutcomes.WithLabelValues(step, outcome).Inc()
	if !messageSteps[step] {
		return
	}
	switch outcome {
	case "Next", "Done":
		m.sendMessages.Inc()
	case "Uncertain", "Check":
		m.sendMessages.Inc()
		m.uncertain.Inc()
	}
}

// Call implements graph.Observer. status 0 means no response. usage is the
// X-App-Usage maximum, or -1 when unknown (the gauge keeps its last value).
func (m *Metrics) Call(kind string, status, _ int, usage float64) {
	if m == nil {
		return
	}
	m.metaCalls.WithLabelValues(kind, strconv.Itoa(status)).Inc()
	if usage >= 0 {
		m.appUsage.Set(usage)
	}
}
