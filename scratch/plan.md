# Plan gt-0gps75

Acceptance boxes:
1. common.sh defaults 6 CPU / 10 GiB, comment says so, no extra lines.
   - deploy/k8s/kind/common.sh:27-28 COLIMA_CPU:-6, COLIMA_MEMORY:-10
   - comment lines 23-26 rewritten (same count, 4 lines)
   - line count stays 109 (shellscripts_test.go ratchet)
2. TestIntegrationKindFreshUp passes with new expected colima start line, fails with old.
   - deploy/k8s/kind_up_integration_test.go:175 --cpu 6 --memory 10 --disk 60
   - Fails with old defaults: calls string would carry --cpu 12 --memory 24.

No refusal branches added. No new code paths.
Integration-tagged file touched: deploy/k8s/kind_up_integration_test.go (test only).
Docs pages: no doc under docs/ states the 12/24 default (checked grep).
