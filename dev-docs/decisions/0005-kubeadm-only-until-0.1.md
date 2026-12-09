# 0005 kubeadm is the only Kubernetes flavour until 0.1

Status: accepted. Decided by the product owner on 2026-12-09.

## Context

RKE2 (through CAPRKE2) offers hardened and FIPS builds and vendor support, at the price of a second set of classes and a second test matrix. It does not combine with Kamaji.

## Decision

kubeadm only until 0.1. RKE2 is "Later", when a user needs it.

## Consequences

- Names of classes and add-on sets leave room for a second flavour; no RKE2 code or tests before 0.1.
