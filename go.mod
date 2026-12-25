module github.com/chargetronic/kemi.iso15118_server

go 1.27

// golang.org/x/* from their official GitHub mirrors (same code; builds in networks
// that reach GitHub but not golang.org).
replace golang.org/x/net => github.com/golang/net v0.44.0

replace golang.org/x/sync => github.com/golang/sync v0.17.0

require (
	github.com/eclipse/paho.mqtt.golang v1.5.2
	github.com/mattn/go-sqlite3 v1.14.55
	github.com/mochi-mqtt/server/v2 v2.7.9
)

require (
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4 // indirect
	github.com/rs/xid v1.4.0 // indirect
	golang.org/x/net v0.55.0 // indirect
	golang.org/x/sync v0.19.0 // indirect
)
