import type { ClusterPodsResponse } from "@/lib/types/clusterPods";
import { baseApi } from "./baseApi";

export const clusterApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		// The gateway's own Kubernetes pods. Meant to be polled.
		getClusterPods: builder.query<ClusterPodsResponse, void>({
			query: () => ({ url: "/cluster/pods" }),
		}),
	}),
});

export const { useGetClusterPodsQuery } = clusterApi;