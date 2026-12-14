import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getErrorMessage, useGetClusterPodsQuery } from "@/lib/store/apis";
import type { ClusterNode, ClusterPod } from "@/lib/types/clusterPods";
import { cn } from "@/lib/utils";
import { useTranslation } from "react-i18next";

const POLLING_INTERVAL_MS = 10_000;
const HIGH_USAGE_FRACTION = 0.85;

function formatBytes(bytes: number): string {
	const gibibytes = bytes / 2 ** 30;
	if (gibibytes >= 1) return `${gibibytes.toFixed(1)} GiB`;
	return `${Math.round(bytes / 2 ** 20)} MiB`;
}

function formatCores(millicores: number): string {
	return millicores >= 1000 ? `${(millicores / 1000).toFixed(2)} cores` : `${millicores}m`;
}

function formatAge(startedAt: string | null): string {
	if (!startedAt) return "-";
	const minutes = Math.max(0, Math.floor((Date.now() - new Date(startedAt).getTime()) / 60_000));
	if (minutes < 60) return `${minutes}m`;
	if (minutes < 60 * 24) return `${Math.floor(minutes / 60)}h`;
	return `${Math.floor(minutes / (60 * 24))}d`;
}

interface UsageBarProps {
	used?: number;
	limit: number;
	label: string;
	testId: string;
}

// Bar of usage against the limit; turns red above HIGH_USAGE_FRACTION of it.
function UsageBar({ used, limit, label, testId }: UsageBarProps) {
	if (used === undefined) return <span className="text-muted-foreground">-</span>;
	const fraction = limit > 0 ? Math.min(used / limit, 1) : 0;
	return (
		<div className="flex min-w-36 flex-col gap-1" data-testid={testId}>
			<div className="bg-muted h-1.5 w-full overflow-hidden rounded-full">
				<div
					className={cn("h-full", fraction > HIGH_USAGE_FRACTION ? "bg-destructive" : "bg-primary")}
					style={{ width: `${fraction * 100}%` }}
				/>
			</div>
			<span className="text-muted-foreground text-xs">{label}</span>
		</div>
	);
}

function NodesTable({ nodes }: { nodes: ClusterNode[] }) {
	const { t } = useTranslation("config");
	return (
		<Card>
			<CardHeader>
				<CardTitle>{t("clusterOverview.nodes.title")}</CardTitle>
			</CardHeader>
			<CardContent>
				<Table>
					<TableHeader>
						<TableRow>
							<TableHead>{t("clusterOverview.nodes.name")}</TableHead>
							<TableHead>{t("clusterOverview.nodes.instanceType")}</TableHead>
							<TableHead>{t("clusterOverview.nodes.capacityType")}</TableHead>
							<TableHead>{t("clusterOverview.nodes.zone")}</TableHead>
							<TableHead>{t("clusterOverview.nodes.allocatable")}</TableHead>
						</TableRow>
					</TableHeader>
					<TableBody>
						{nodes.map((node) => (
							<TableRow key={node.name} data-testid={`cluster-node-row-${node.name}`}>
								<TableCell className="font-mono text-xs">{node.name}</TableCell>
								<TableCell>{node.instance_type || "-"}</TableCell>
								<TableCell>
									{node.capacity_type ? (
										<Badge variant={node.capacity_type === "spot" ? "secondary" : "outline"}>{node.capacity_type}</Badge>
									) : (
										"-"
									)}
								</TableCell>
								<TableCell>{node.zone || "-"}</TableCell>
								<TableCell>
									{formatCores(node.cpu_allocatable_millicores)} / {formatBytes(node.memory_allocatable_bytes)}
								</TableCell>
							</TableRow>
						))}
					</TableBody>
				</Table>
			</CardContent>
		</Card>
	);
}

function PodsTable({ pods }: { pods: ClusterPod[] }) {
	const { t } = useTranslation("config");
	return (
		<Card>
			<CardHeader>
				<CardTitle>{t("clusterOverview.pods.title")}</CardTitle>
			</CardHeader>
			<CardContent>
				<Table>
					<TableHeader>
						<TableRow>
							<TableHead>{t("clusterOverview.pods.name")}</TableHead>
							<TableHead>{t("clusterOverview.pods.node")}</TableHead>
							<TableHead>{t("clusterOverview.pods.status")}</TableHead>
							<TableHead>{t("clusterOverview.pods.age")}</TableHead>
							<TableHead>{t("clusterOverview.pods.restarts")}</TableHead>
							<TableHead>{t("clusterOverview.pods.cpu")}</TableHead>
							<TableHead>{t("clusterOverview.pods.memory")}</TableHead>
						</TableRow>
					</TableHeader>
					<TableBody>
						{pods.map((pod) => (
							<TableRow key={pod.name} data-testid={`cluster-pod-row-${pod.name}`}>
								<TableCell className="font-mono text-xs">{pod.name}</TableCell>
								<TableCell className="font-mono text-xs">{pod.node || "-"}</TableCell>
								<TableCell>
									<Badge variant={pod.ready ? "secondary" : "destructive"}>
										{pod.phase}
										{pod.ready ? "" : ` (${t("clusterOverview.pods.notReady")})`}
									</Badge>
								</TableCell>
								<TableCell>{formatAge(pod.started_at)}</TableCell>
								<TableCell>{pod.restarts}</TableCell>
								<TableCell>
									<UsageBar
										testId={`cluster-pod-cpu-${pod.name}`}
										used={pod.cpu_usage_millicores}
										limit={pod.cpu_limit_millicores}
										label={t("clusterOverview.pods.cpuDetail", {
											used: formatCores(pod.cpu_usage_millicores ?? 0),
											request: formatCores(pod.cpu_request_millicores),
											limit: pod.cpu_limit_millicores ? formatCores(pod.cpu_limit_millicores) : "-",
										})}
									/>
								</TableCell>
								<TableCell>
									<UsageBar
										testId={`cluster-pod-memory-${pod.name}`}
										used={pod.memory_usage_bytes}
										limit={pod.memory_limit_bytes}
										label={t("clusterOverview.pods.memoryDetail", {
											used: formatBytes(pod.memory_usage_bytes ?? 0),
											limit: pod.memory_limit_bytes ? formatBytes(pod.memory_limit_bytes) : "-",
										})}
									/>
								</TableCell>
							</TableRow>
						))}
					</TableBody>
				</Table>
			</CardContent>
		</Card>
	);
}

export default function GatewayPodsView() {
	const { t } = useTranslation("config");
	const { data, error, isLoading } = useGetClusterPodsQuery(undefined, { pollingInterval: POLLING_INTERVAL_MS });

	if (isLoading) return <Skeleton className="h-64 w-full" />;
	if (error || !data) {
		return (
			<Alert variant="destructive" data-testid="cluster-overview-error">
				<AlertTitle>{t("clusterOverview.loadFailed")}</AlertTitle>
				<AlertDescription>{error ? getErrorMessage(error) : ""}</AlertDescription>
			</Alert>
		);
	}
	if (!data.available) {
		return (
			<div className="text-muted-foreground flex flex-col items-center gap-2 py-16 text-center" data-testid="cluster-overview-unavailable">
				<h1 className="text-xl font-medium">{t("clusterOverview.unavailableTitle")}</h1>
				<p className="text-sm">{data.reason}</p>
			</div>
		);
	}

	const sectionErrorTitles = {
		metrics: t("clusterOverview.sectionErrors.metrics"),
		nodes: t("clusterOverview.sectionErrors.nodes"),
		autoscaler: t("clusterOverview.sectionErrors.autoscaler"),
	};
	const sectionErrors = Object.entries(data.errors ?? {}).filter(([, message]) => message) as [keyof typeof sectionErrorTitles, string][];
	const autoscaler = data.autoscaler;
	return (
		<div className="flex flex-col gap-4" data-testid="cluster-overview">
			{sectionErrors.map(([section, message]) => (
				<Alert key={section} data-testid={`cluster-overview-error-${section}`}>
					<AlertTitle>{sectionErrorTitles[section]}</AlertTitle>
					<AlertDescription>{message}</AlertDescription>
				</Alert>
			))}
			{autoscaler && (
				<Card data-testid="cluster-autoscaler">
					<CardHeader>
						<CardTitle>{t("clusterOverview.autoscaler.title", { name: autoscaler.name })}</CardTitle>
					</CardHeader>
					<CardContent className="flex flex-wrap gap-8 text-sm">
						<span>
							{t("clusterOverview.autoscaler.replicas", {
								current: autoscaler.current_replicas,
								desired: autoscaler.desired_replicas,
								min: autoscaler.min_replicas,
								max: autoscaler.max_replicas,
							})}
						</span>
						{autoscaler.cpu_current_utilization_percent !== undefined && (
							<span>
								{t("clusterOverview.autoscaler.cpu", {
									current: autoscaler.cpu_current_utilization_percent,
									target: autoscaler.cpu_target_utilization_percent ?? "-",
								})}
							</span>
						)}
					</CardContent>
				</Card>
			)}
			{data.nodes.length > 0 && <NodesTable nodes={data.nodes} />}
			{data.pods.length > 0 ? (
				<PodsTable pods={data.pods} />
			) : (
				<p className="text-muted-foreground py-8 text-center text-sm">{t("clusterOverview.noPods", { namespace: data.namespace })}</p>
			)}
		</div>
	);
}