module github.com/grafana/pyroscope/antithesis/pyroscope/driver

go 1.26.1

replace github.com/grafana/pyroscope/api => ../../../api

require (
	connectrpc.com/connect v1.19.2
	github.com/antithesishq/antithesis-sdk-go v0.9.0
	github.com/grafana/pyroscope/api v1.6.0
	google.golang.org/protobuf v1.36.12
	hegel.dev/go/hegel v0.10.6
)

require (
	github.com/ebitengine/purego v0.12.0-alpha.1.0.20261015130536-d456b1bb95e8 // indirect
	github.com/google/gnostic v0.7.1 // indirect
	github.com/google/gnostic-models v0.7.0 // indirect
	github.com/gorilla/mux v1.8.1 // indirect
	github.com/planetscale/vtprotobuf v0.6.1-0.20250313105119-ba97887b0a25 // indirect
	go.yaml.in/yaml/v3 v3.0.4 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261026165753-2ffab32bce7e // indirect
	google.golang.org/grpc v1.83.2 // indirect
)
