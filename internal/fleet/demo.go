package fleet

import "time"

func seedDemoData(s *Service) {
	now := s.nowFn()
	tsNow := utcISO(now)
	tsPrev := utcISO(now.Add(-2 * time.Minute))
	tsExec := utcISO(now.Add(-6 * time.Minute))

	s.mu.Lock()
	defer s.mu.Unlock()

	s.demoOverviewColab = ColabOverview{
		Channel:           "colab-cli",
		Configured:        true,
		AuthStatus:        "ok",
		BalanceCU:         2006.72,
		RateCUPerHr:       5.46,
		ActiveAssignments: 2,
		MaxActiveSessions: 3,
		ReservedSlots:     1,
		WindowIndex:       14,
		NextWindowAt:      utcISO(now.Add(10 * time.Minute)),
		PacingGridSec:     900,
		MinProbeGapSec:    12,
	}
	s.demoOverviewAutoDL = AutoDLOverview{
		Channel:          "openapi",
		Configured:       true,
		AvailableYuan:    248.50,
		AssetsMilliYuan:  250000,
		BlockedMilliYuan: 1500,
		VoucherYuan:      20.00,
		ActiveInstances:  1,
	}

	s.nodes = map[string]*Node{
		"colab:hub-xq-l4-2": {
			ID:           "colab:hub-xq-l4-2",
			Name:         "hub-xq-l4-2",
			Provider:     "colab",
			ProviderID:   "gpu-l4-s-demo-l42",
			SlotID:       "slot-evaluator",
			Role:         "evaluator",
			Status:       "running",
			GPUModel:     "NVIDIA L4",
			GPUCount:     1,
			VRAMGB:       22,
			Region:       "colab-managed",
			MachineShape: "Standard",
			CostPerHour:  2.73,
			Currency:     "CU",
			Keepalive: KeepaliveNodeState{
				Enabled:     true,
				State:       "OK",
				LastLSAt:    tsPrev,
				LastExecAt:  tsExec,
				LSOKCount:   42,
				ExecOKCount: 9,
			},
			Tailscale: TailscaleNodeState{
				Enabled:    true,
				IP:         "100.80.12.21",
				Hostname:   "gpufleet-colab-l4-2",
				DeviceID:   "demo-dev-l42",
				Online:     true,
				Mode:       "userspace",
				Relay:      "derp-gz",
				LastSeenAt: tsNow,
			},
			CreatedAt: utcISO(now.Add(-4 * time.Hour)),
		},
		"colab:hub-xq-l4-1": {
			ID:           "colab:hub-xq-l4-1",
			Name:         "hub-xq-l4-1",
			Provider:     "colab",
			ProviderID:   "gpu-l4-s-demo-l41",
			SlotID:       "slot-actor",
			Role:         "actor",
			Status:       "running",
			GPUModel:     "NVIDIA L4",
			GPUCount:     1,
			VRAMGB:       22,
			Region:       "colab-managed",
			MachineShape: "Standard",
			CostPerHour:  2.73,
			Currency:     "CU",
			Keepalive: KeepaliveNodeState{
				Enabled:     true,
				State:       "OK",
				LastLSAt:    tsPrev,
				LastExecAt:  tsExec,
				LSOKCount:   24,
				ExecOKCount: 6,
			},
			Tailscale: TailscaleNodeState{
				Enabled:    true,
				IP:         "100.80.12.22",
				Hostname:   "gpufleet-colab-l4-1",
				DeviceID:   "demo-dev-l41",
				Online:     true,
				Mode:       "userspace",
				Relay:      "direct",
				LastSeenAt: tsNow,
			},
			CreatedAt: utcISO(now.Add(-2 * time.Hour)),
		},
		"autodl:pro-demo4090a1": {
			ID:           "autodl:pro-demo4090a1",
			Name:         "autodl-west-4090",
			Provider:     "autodl",
			ProviderID:   "pro-demo4090a1",
			SlotID:       "slot-burst",
			Role:         "actor",
			Status:       "running",
			GPUModel:     "RTX 4090",
			GPUCount:     1,
			VRAMGB:       48,
			Region:       "westDC2",
			MachineShape: "v-48g",
			CostPerHour:  2.68,
			Currency:     "CNY",
			SSHCommand:   "ssh -p 34222 root@connect.westdc2.autodl.example",
			JupyterURL:   "https://jupyter-demo.autodl.example:8443",
			Keepalive: KeepaliveNodeState{
				Enabled: false,
				State:   "N/A",
			},
			Tailscale: TailscaleNodeState{
				Enabled:    true,
				IP:         "100.80.14.88",
				Hostname:   "gpufleet-autodl-4090",
				DeviceID:   "demo-dev-4090",
				Online:     true,
				Mode:       "userspace",
				Relay:      "direct",
				LastSeenAt: tsNow,
			},
			CreatedAt: utcISO(now.Add(-90 * time.Minute)),
		},
	}

	s.slots = []SlotSpec{
		{
			ID:                "slot-learner",
			Role:              "learner",
			Priority:          100,
			ReserveColabQuota: true,
			TargetCount:       1,
			JoinTailscale:     true,
			KeepaliveEnabled:  true,
			AssignedNodeIDs:   []string{},
			State:             "hunting",
			LastAttemptAt:     tsPrev,
			LastError:         "Colab G4/A100/H100 returned 503 Service Unavailable; waiting next 15m window",
			Candidates: []CandidateSpec{
				{Provider: "colab", GPU: "G4"},
				{Provider: "colab", GPU: "A100", HighMem: true},
				{Provider: "colab", GPU: "H100"},
				{Provider: "autodl", GPU: "pro6000-p", Region: "westDC2", MaxPriceYuan: 5.2},
			},
		},
		{
			ID:               "slot-evaluator",
			Role:             "evaluator",
			Priority:         60,
			TargetCount:      1,
			JoinTailscale:    true,
			KeepaliveEnabled: true,
			AssignedNodeIDs:  []string{"colab:hub-xq-l4-2"},
			State:            "satisfied",
			LastAttemptAt:    tsExec,
			Candidates: []CandidateSpec{
				{Provider: "colab", GPU: "L4"},
			},
		},
		{
			ID:               "slot-actor",
			Role:             "actor",
			Priority:         40,
			TargetCount:      1,
			JoinTailscale:    true,
			KeepaliveEnabled: true,
			AssignedNodeIDs:  []string{"colab:hub-xq-l4-1"},
			State:            "satisfied",
			LastAttemptAt:    tsExec,
			Candidates: []CandidateSpec{
				{Provider: "colab", GPU: "L4"},
				{Provider: "autodl", GPU: "v-48g", Region: "westDC2", MaxPriceYuan: 2.9},
			},
		},
		{
			ID:               "slot-burst",
			Role:             "actor",
			Priority:         30,
			TargetCount:      1,
			JoinTailscale:    true,
			KeepaliveEnabled: false,
			AssignedNodeIDs:  []string{"autodl:pro-demo4090a1"},
			State:            "satisfied",
			LastAttemptAt:    tsPrev,
			Candidates: []CandidateSpec{
				{Provider: "autodl", GPU: "v-48g", Region: "westDC2", MaxPriceYuan: 2.9},
			},
		},
	}

	s.demoStock = []StockEntry{
		{Region: "westDC2", GPUModel: "RTX 4090", SpecUUIDHint: "v-48g", IdleGPUs: 42, TotalGPUs: 512, ChipCorp: "nvidia", CPUArch: "x86", CheckedAt: tsNow},
		{Region: "westDC2", GPUModel: "RTX PRO 6000", SpecUUIDHint: "pro6000-p", IdleGPUs: 6, TotalGPUs: 48, ChipCorp: "nvidia", CPUArch: "x86", CheckedAt: tsNow},
		{Region: "westDC2", GPUModel: "RTX 5090", SpecUUIDHint: "5090-p", IdleGPUs: 11, TotalGPUs: 96, ChipCorp: "nvidia", CPUArch: "x86", CheckedAt: tsNow},
		{Region: "westDC3", GPUModel: "RTX 4090D", SpecUUIDHint: "4090D", IdleGPUs: 19, TotalGPUs: 160, ChipCorp: "nvidia", CPUArch: "x86", CheckedAt: tsNow},
		{Region: "beijingDC2", GPUModel: "RTX 4090", SpecUUIDHint: "v-48g", IdleGPUs: 8, TotalGPUs: 240, ChipCorp: "nvidia", CPUArch: "x86", CheckedAt: tsNow},
		{Region: "neimengDC1", GPUModel: "H800", SpecUUIDHint: "h800", IdleGPUs: 3, TotalGPUs: 64, ChipCorp: "nvidia", CPUArch: "x86", CheckedAt: tsNow},
	}

	s.demoProbes = []ColabProbeEntry{
		{GPU: "G4", HighMem: false, LastProbeAt: tsPrev, LastOutcome: "503 Service Unavailable", ElapsedMS: 31210},
		{GPU: "A100", HighMem: true, LastProbeAt: tsPrev, LastOutcome: "503 Service Unavailable", ElapsedMS: 31360},
		{GPU: "H100", HighMem: false, LastProbeAt: tsPrev, LastOutcome: "503 Service Unavailable", ElapsedMS: 31740},
		{GPU: "L4", HighMem: false, LastProbeAt: utcISO(now.Add(-2 * time.Hour)), LastOutcome: "Session READY", ElapsedMS: 3780},
	}

	s.events.Publish("boot", "system", "", "", "info", "gpufleet started in interactive demo mode", "demo nodes=3 tailnet=online")
	s.events.Publish("keepalive_ok", "colab", "colab:hub-xq-l4-2", "slot-evaluator", "info", "colab ls & exec heartbeat OK", "ls_ok=42 exec_ok=9")
	s.events.Publish("tailscale_ready", "autodl", "autodl:pro-demo4090a1", "slot-burst", "info", "userspace tailscaled joined tailnet", "ip=100.80.14.88 socks5=127.0.0.1:1055")
	s.events.Publish("hunter_window", "colab", "", "slot-learner", "warn", "Window 14: G4/A100/H100 unavailable (503); pacing next attempt at +15m boundary", "")
}
