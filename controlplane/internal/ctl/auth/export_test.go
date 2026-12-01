package auth

// ListenLoopbackForTest is listenLoopback, whose listen function tests
// replace to make [::1] fail as they need.
var ListenLoopbackForTest = listenLoopback
