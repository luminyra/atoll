module github.com/luminyra/atoll/integration

go 1.27.0

replace (
	github.com/luminyra/atoll/sdk => ../sdk
	github.com/luminyra/atoll/tools => ../tools
)

require (
	github.com/jackc/pgx/v5 v5.13.0
	github.com/luminyra/atoll/sdk v0.1.0
	github.com/luminyra/atoll/tools v0.1.0
	github.com/luminyra/keel v0.5.1-0.20261223171732-43f05c85c0a8
	github.com/luminyra/loom v0.7.1
	github.com/luminyra/ward/sdk v0.9.0
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/luminyra/codec v0.6.0 // indirect
	github.com/luminyra/coll v0.1.2 // indirect
	github.com/luminyra/conc v0.5.1 // indirect
	github.com/luminyra/disc v0.6.0 // indirect
	github.com/luminyra/dove v0.6.0 // indirect
	github.com/luminyra/dove/envelope v0.1.0 // indirect
	github.com/luminyra/errs v0.2.0 // indirect
	github.com/luminyra/fp v0.3.0 // indirect
	github.com/luminyra/hail v0.10.0 // indirect
	github.com/luminyra/resil v0.8.0 // indirect
	github.com/luminyra/rx v0.3.2 // indirect
	github.com/luminyra/seal v0.10.0 // indirect
	github.com/luminyra/toll v0.4.6 // indirect
	github.com/luminyra/trans v0.8.0 // indirect
	github.com/luminyra/trans/proto v0.3.4 // indirect
	github.com/luminyra/trans/rest v0.7.0 // indirect
	github.com/luminyra/trans/rpc v0.8.0 // indirect
	github.com/luminyra/trans/sse v0.3.1 // indirect
	github.com/luminyra/veto v0.4.0 // indirect
	github.com/luminyra/ward/api v0.7.0 // indirect
	github.com/luminyra/ward/event v0.3.0 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261214173527-5f09e1c32006 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261208174415-ec42e8b014cb // indirect
	google.golang.org/grpc v1.86.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)
