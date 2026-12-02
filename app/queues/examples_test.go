package queueworker

import "testing"

// The shipped autoscale example must stay loadable and valid.
func TestAutoscaleExampleIsValid(t *testing.T) {
	cfg, err := LoadFile("../../examples/autoscale.yaml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	qy := cfg.Queues["asdemo"]
	q, _ := qy.ToQueueAndSubQueues("asdemo")
	asc := q.Deployment.Autoscale
	if asc == nil || !asc.Enabled || len(asc.ScaleUp) != 5 || asc.BootTimeout != "20m" {
		t.Fatalf("autoscale block not loaded as expected: %+v", asc)
	}
	if got := asc.ScaleUp[2].SubQueues; len(got) != 1 || got[0] != "premium" {
		t.Errorf("latency trigger sub_queues = %v, want [premium]", got)
	}
	if got := asc.ScaleUp[3]; got.Trigger != TriggerEstimatedWait || got.MaxWait != "5m" {
		t.Errorf("estimated_wait trigger = %+v, want max_wait 5m", got)
	}
	if asc.Instance == nil || asc.Instance.MinRAMGB != 32 || asc.Instance.MinVCPU != 8 {
		t.Errorf("instance min_ram_gb/min_vcpu not loaded: %+v", asc.Instance)
	}
}

// The shipped alerts example must stay loadable and valid.
func TestAlertsExampleIsValid(t *testing.T) {
	cfg, err := LoadFile("../../examples/alerts.yaml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Alerts == nil || !cfg.Alerts.Enabled || len(cfg.Alerts.Rules) != 5 {
		t.Fatalf("alerts block not loaded: %+v", cfg.Alerts)
	}
	got := EffectiveAlertRules(cfg.Alerts.Rules, cfg.Queues["reports"].Alerts)
	if len(got) != 5 { // no_workers, latency (2m), estimated_wait, autoscale_failure, pending; worker_unhealthy off
		t.Fatalf("reports effective rules = %+v", got)
	}
	if len(EffectiveAlertRules(cfg.Alerts.Rules, cfg.Queues["nightly-batch"].Alerts)) != 0 {
		t.Fatal("nightly-batch should be muted")
	}
}
