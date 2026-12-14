// Response of GET /api/cluster/pods. CPU is in millicores, memory in bytes.
export interface ClusterPod {
	name: string;
	node: string;
	phase: string;
	ready: boolean;
	restarts: number;
	started_at: string | null;
	pod_ip: string;
	cpu_usage_millicores?: number;
	memory_usage_bytes?: number;
	cpu_request_millicores: number;
	cpu_limit_millicores: number;
	memory_request_bytes: number;
	memory_limit_bytes: number;
}

export interface ClusterNode {
	name: string;
	instance_type: string;
	capacity_type: string;
	zone: string;
	cpu_allocatable_millicores: number;
	memory_allocatable_bytes: number;
}

export interface ClusterAutoscaler {
	name: string;
	min_replicas: number;
	max_replicas: number;
	current_replicas: number;
	desired_replicas: number;
	cpu_target_utilization_percent?: number;
	cpu_current_utilization_percent?: number;
}

export interface ClusterPodsResponse {
	available: boolean;
	reason?: string;
	namespace: string;
	generated_at: string;
	pods: ClusterPod[];
	nodes: ClusterNode[];
	autoscaler?: ClusterAutoscaler;
	errors?: { metrics?: string; nodes?: string; autoscaler?: string };
}