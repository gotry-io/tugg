// Package vz starts virtual machines with macOS through Apple's Virtualization framework, and prepares them
// (docs/design/macos-machines.md). It calls the framework without a compiler of Apple's. macOS lets only a
// program do that which has the entitlement in Entitlements.
package vz
