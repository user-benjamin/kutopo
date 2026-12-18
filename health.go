package main

import corev1 "k8s.io/api/core/v1"

// ContainerInfo exposes lifecycle facts only. Kubelet messages, logs and
// environment variables stay out of the topology snapshot.
type ContainerInfo struct {
	Name     string    `json:"name"`
	Init     bool      `json:"init,omitempty"`
	Ready    bool      `json:"ready"`
	Restarts int32     `json:"restarts"`
	State    string    `json:"state"`
	Reason   string    `json:"reason,omitempty"`
	ExitCode *int32    `json:"exitCode,omitempty"`
	LastExit *ExitInfo `json:"lastExit,omitempty"`
}

type ExitInfo struct {
	Reason string `json:"reason"`
	Code   int32  `json:"code"`
}

func containerInfo(cs *corev1.ContainerStatus, init bool) ContainerInfo {
	c := ContainerInfo{Name: cs.Name, Init: init, Ready: cs.Ready, Restarts: cs.RestartCount}
	state := cs.State
	switch {
	case state.Waiting != nil:
		c.State, c.Reason = "Waiting", state.Waiting.Reason
	case state.Terminated != nil:
		c.State, c.Reason = "Terminated", state.Terminated.Reason
		code := state.Terminated.ExitCode
		c.ExitCode = &code
	case state.Running != nil:
		c.State = "Running"
	default:
		c.State = "Unknown"
	}
	if last := cs.LastTerminationState.Terminated; last != nil {
		c.LastExit = &ExitInfo{Reason: last.Reason, Code: last.ExitCode}
	}
	return c
}

func (p *PodInfo) setHealth(status *corev1.PodStatus) {
	// Readiness gates can keep the pod unready even with all containers ready.
	p.ReadyCondition = corev1.ConditionUnknown
	for _, cond := range status.Conditions {
		if cond.Type == corev1.PodReady {
			p.ReadyCondition = cond.Status
			break
		}
	}

	p.Containers = make([]ContainerInfo, 0, len(status.InitContainerStatuses)+len(status.ContainerStatuses))
	for i := range status.InitContainerStatuses {
		p.Containers = append(p.Containers, containerInfo(&status.InitContainerStatuses[i], true))
	}
	for i := range status.ContainerStatuses {
		p.Containers = append(p.Containers, containerInfo(&status.ContainerStatuses[i], false))
	}
	for _, c := range p.Containers {
		p.Restarts += c.Restarts
		if !c.Init && c.Ready {
			p.ReadyContainers++
		}
	}
	p.Health = p.healthStatus()
}

// Preserve ADR-0002 precedence. A previous crash is useful history but
// cannot explain the current state of a recovered pod.
func (p *PodInfo) healthStatus() string {
	switch {
	case p.Stale:
		return "Stale"
	case p.Terminating:
		return "Terminating"
	}
	switch corev1.PodPhase(p.Phase) {
	case corev1.PodFailed, corev1.PodSucceeded:
		return p.Phase
	case corev1.PodPending, corev1.PodRunning:
		// Only active pods can be blocked on a container.
	default:
		return "Unknown"
	}
	for _, c := range p.Containers {
		if c.State != "Waiting" {
			continue
		}
		switch c.Reason {
		case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull":
			return c.Reason
		}
	}
	if p.Phase == string(corev1.PodPending) {
		return p.Phase
	}
	switch p.ReadyCondition {
	case corev1.ConditionTrue:
		return "Ready"
	case corev1.ConditionFalse:
		return "NotReady"
	default:
		return "Unknown"
	}
}
