package collector

import (
	"sync"
	"time"

	"github.com/dbohry/swtop/internal/config"
	"github.com/dbohry/swtop/internal/model"
	"github.com/dbohry/swtop/internal/probe"
	"github.com/dbohry/swtop/internal/sshx"
)

type Collector struct {
	interval time.Duration
	timeout  time.Duration
	nodes    []config.NodeConfig

	mu    sync.Mutex
	state map[string]model.NodeSnapshot

	out chan model.ClusterSnapshot
}

func New(cfg *config.Config) *Collector {
	nodes := make([]config.NodeConfig, 0, len(cfg.Nodes)+len(cfg.Servers))
	nodes = append(nodes, cfg.Nodes...)
	nodes = append(nodes, cfg.Servers...)

	state := make(map[string]model.NodeSnapshot, len(nodes))
	for _, n := range nodes {
		state[n.Name] = model.NodeSnapshot{Name: n.Name, Address: n.Address, Role: n.Role, Docker: n.Docker}
	}
	return &Collector{
		interval: cfg.PollInterval.AsDuration(),
		timeout:  cfg.SSH.Timeout.AsDuration(),
		nodes:    nodes,
		state:    state,
		out:      make(chan model.ClusterSnapshot, 1),
	}
}

func (c *Collector) Snapshots() <-chan model.ClusterSnapshot { return c.out }

func (c *Collector) Run(stop <-chan struct{}) {
	var wg sync.WaitGroup
	for _, n := range c.nodes {
		wg.Add(1)
		go func(n config.NodeConfig) {
			defer wg.Done()
			c.pollNode(n, stop)
		}(n)
	}
	c.publish()
	wg.Wait()
}

func (c *Collector) pollNode(n config.NodeConfig, stop <-chan struct{}) {
	client := sshx.New(sshx.Config{
		Host:          n.Address,
		Port:          n.Port,
		User:          n.User,
		IdentityFile:  n.IdentityFile,
		Timeout:       c.timeout,
		ClientVersion: n.ClientVersion,
	})
	defer client.Close()

	var prev *probe.Sample
	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	// After a failure, back off exponentially (capped) instead of reconnecting
	// every tick: hammering a host with failing SSH handshakes is what gets a
	// client IP auto-blacklisted (fail2ban, NAS "defender" features, ...).
	failures := 0
	var nextAttempt time.Time
	attempt := func() {
		if time.Now().Before(nextAttempt) {
			return
		}
		if c.runOnce(n, client, &prev) {
			failures = 0
			nextAttempt = time.Time{}
			return
		}
		failures++
		nextAttempt = time.Now().Add(backoff(c.interval, failures))
	}

	attempt()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			attempt()
		}
	}
}

const maxBackoff = time.Minute

// backoff returns the wait before retrying after the given number of
// consecutive failures: one poll interval for the first failure, doubling
// each time up to maxBackoff.
func backoff(interval time.Duration, failures int) time.Duration {
	d := interval
	for i := 1; i < failures && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

func (c *Collector) runOnce(n config.NodeConfig, client *sshx.Client, prev **probe.Sample) bool {
	script := probe.ServerScript
	if n.Docker {
		script = probe.Script
	}
	output, err := client.Run(script)
	if err != nil {
		c.mu.Lock()
		c.state[n.Name] = model.NodeSnapshot{
			Name: n.Name, Address: n.Address, Role: n.Role, Docker: n.Docker,
			Online: false, Err: err.Error(), UpdatedAt: time.Now(),
		}
		c.mu.Unlock()
		c.publish()
		*prev = nil
		return false
	}

	host, containers, processes, sample := probe.Parse(output, *prev)
	*prev = &sample
	for i := range containers {
		containers[i].Node = n.Name
	}

	c.mu.Lock()
	c.state[n.Name] = model.NodeSnapshot{
		Name: n.Name, Address: n.Address, Role: n.Role, Docker: n.Docker,
		Online: true, Host: host, Containers: containers, Processes: processes, UpdatedAt: time.Now(),
	}
	c.mu.Unlock()
	c.publish()
	return true
}

func (c *Collector) publish() {
	c.mu.Lock()
	nodes := make([]model.NodeSnapshot, 0, len(c.nodes))
	for _, n := range c.nodes {
		nodes = append(nodes, c.state[n.Name])
	}
	c.mu.Unlock()

	snap := model.ClusterSnapshot{Nodes: nodes, UpdatedAt: time.Now()}
	select {
	case c.out <- snap:
	default:
		select {
		case <-c.out:
		default:
		}
		c.out <- snap
	}
}
