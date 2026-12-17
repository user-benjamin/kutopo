package main

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestPodHealth(t *testing.T) {
	for _, tc := range []struct {
		name            string
		phase           corev1.PodPhase
		ready           corev1.ConditionStatus
		waiting         string
		stale, deleting bool
		want            string
	}{
		{"serving", corev1.PodRunning, corev1.ConditionTrue, "", false, false, "Ready"},
		{"gate failing", corev1.PodRunning, corev1.ConditionFalse, "", false, false, "NotReady"},
		{"missing condition", corev1.PodRunning, "", "", false, false, "Unknown"},
		{"unknown readiness", corev1.PodRunning, corev1.ConditionUnknown, "", false, false, "Unknown"},
		{"unknown phase", corev1.PodUnknown, corev1.ConditionTrue, "", false, false, "Unknown"},
		{"starting", corev1.PodPending, "", "ContainerCreating", false, false, "Pending"},
		{"crashing", corev1.PodRunning, corev1.ConditionFalse, "CrashLoopBackOff", false, false, "CrashLoopBackOff"},
		{"pull failed", corev1.PodPending, "", "ErrImagePull", false, false, "ErrImagePull"},
		{"pull retry", corev1.PodPending, "", "ImagePullBackOff", false, false, "ImagePullBackOff"},
		{"completed", corev1.PodSucceeded, corev1.ConditionFalse, "", false, false, "Succeeded"},
		{"terminal failure", corev1.PodFailed, "", "CrashLoopBackOff", false, false, "Failed"},
		{"deleting", corev1.PodRunning, corev1.ConditionTrue, "", false, true, "Terminating"},
		{"deleting while crashing", corev1.PodRunning, corev1.ConditionFalse, "CrashLoopBackOff", false, true, "Terminating"},
		{"stale ready", corev1.PodRunning, corev1.ConditionTrue, "", true, false, "Stale"},
		{"stale deleting", corev1.PodPending, "", "ErrImagePull", true, true, "Stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := makePod("ns", "pod", "worker", tc.phase, tc.deleting)
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.ContainersReady, Status: corev1.ConditionTrue}}
			if tc.ready != "" {
				p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodReady, Status: tc.ready})
			}
			cs := corev1.ContainerStatus{Name: "c", Ready: true}
			if tc.waiting != "" {
				cs.Ready = false
				cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: tc.waiting}
			}
			p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
			got := assembleSnapshot("test", []*corev1.Node{makeNode("worker", !tc.stale)}, []*corev1.Pod{p}, nil).Pods[0]
			if got.Health != tc.want || got.Phase != string(tc.phase) {
				t.Fatalf("phase %q, health %q, want %q, %q", got.Phase, got.Health, tc.phase, tc.want)
			}
		})
	}
}

func TestContainerHealthAndRecovery(t *testing.T) {
	p := makePod("ns", "pod", "worker", corev1.PodPending, false)
	snapshot := func() PodInfo {
		return assembleSnapshot("test", []*corev1.Node{makeNode("worker", true)}, []*corev1.Pod{p}, nil).Pods[0]
	}
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{{
		Name: "setup", RestartCount: 2,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "private-message"}},
	}}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "c", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}}
	got := snapshot()
	if got.Health != "ImagePullBackOff" || !got.Containers[0].Init || got.Containers[0].Reason != "ImagePullBackOff" {
		t.Fatalf("missing init failure: %+v", got)
	}

	p.Status.Phase = corev1.PodRunning
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	p.Status.InitContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", ExitCode: 0}}
	p.Status.ContainerStatuses[0] = corev1.ContainerStatus{
		Name: "c", Ready: true, RestartCount: 1,
		State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, Message: "private-message"}},
	}
	got = snapshot()
	if got.Health != "Ready" || got.ReadyCondition != corev1.ConditionTrue || got.Restarts != 3 || got.ReadyContainers != 1 || got.TotalContainers != 1 {
		t.Fatalf("unexpected health after recovery: %+v", got)
	}
	c := got.Containers[1]
	if !c.Ready || c.State != "Running" || c.Restarts != 1 || c.ExitCode != nil || c.LastExit == nil || c.LastExit.Reason != "OOMKilled" || c.LastExit.Code != 137 {
		t.Fatalf("unexpected container details: %+v", c)
	}
	data, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(data), `"exitCode":0`) || strings.Contains(string(data), "private-message") {
		t.Fatalf("expected a zero exit code and no raw messages: %s, %v", data, err)
	}
}
