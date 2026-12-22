# 0017 Addresses are claimed one by one; one address per hosted cluster

Status: accepted. Decided by the product owner on 2026-12-09. While the management cluster runs in kind, hosted clusters use ports instead of an address each: [0037](0037-hosted-endpoints-and-quota.md).

## Context

The spec gave each cluster "a per-cluster slice of the tenant range" without saying how it is cut, and did not say where the API address of a hosted cluster comes from ([proposal 0001](../proposals/0001-spec-gaps.md), gap 8).

## Decision

A tenant has two ranges, `addresses` (nodes and API servers) and `loadBalancerAddresses`. Every address is claimed from them when needed; nothing is sliced per cluster in advance. A cluster asks for a number of load balancer addresses through a class variable. Each hosted cluster gets one API address from the range `hostedControlPlaneAddresses` of its `ProxmoxEnvironment`, in the management network.

## Consequences

- The number of clusters is bounded by quota and free addresses, not by slice arithmetic.
- New fields in the `kurnik.run` API: `Tenant.spec.network.loadBalancerAddresses`, `ProxmoxEnvironment.spec.hostedControlPlaneAddresses` (and `bootstrapStorage`, spec section 8).
- The tenant firewall allows the hosted control plane range.
- One shared address for all hosted API servers, routed by server name, is "Later".
