// Copyright 2024 OpenVidu
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package openviduconfig

import (
	"time"
)

const DefaultCleanupInterval = 3 * time.Minute

type OpenViduConfig struct {
	Analytics AnalyticsConfig `yaml:"analytics,omitempty"`
	// Alias of LiveKit's node_stats.host_cpu, which config.NewConfig turns on when this is true: node selection then
	// sees the CPU load of the whole host instead of the server container's own.
	UseGlobalCpuMonitoring bool `yaml:"use_global_cpu_monitoring,omitempty"`
	// How often each node removes dead nodes and reconciles the entities they left behind
	CleanupInterval time.Duration `yaml:"cleanup_interval,omitempty"`
	// Egress participants that connect to a private address (the ws_url of Egress) get only the
	// private IPs of the node as ICE candidates and no STUN or TURN server, so the media they
	// record stays in the private network of the deployment. One that connects to a public
	// address is treated as any other participant. Set to true to treat every Egress participant
	// that way.
	EgressPublicCandidates bool `yaml:"egress_public_candidates,omitempty"`
}

// NodePrivateIP is the address the other nodes of the cluster reach this node at. OpenVidu
// Community runs in a single node, which has none.
func (c OpenViduConfig) NodePrivateIP() string {
	return ""
}

func (c OpenViduConfig) GetCleanupInterval() time.Duration {
	if c.CleanupInterval <= 0 {
		return DefaultCleanupInterval
	}
	return c.CleanupInterval
}
