module github.com/sunilmehta-si/k8s-gpu-cost-scanner

go 1.27

// Go 1.27.5 fixes four standard-library vulnerabilities govulncheck finds reachable from gpucost: GO-2026-7038 in
// encoding/json and GO-2026-7049, GO-2026-7051 and GO-2026-7052 in net/http. It is a security release, so it is
// taken before the usual 14 days.
toolchain go1.27.5
