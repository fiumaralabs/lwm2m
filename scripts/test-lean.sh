#!/usr/bin/env bash
# Runs the tests that the lean UDP transport has to pass in phase 2 of #976, on
# that transport. The list is the phase 2 gate of doc/design/udp-transport.md
# §4.3; it grows with each phase. Arguments go to go test.
#
# GOFLAGS, not -tags: tests that build lwm2md get the tag too.
set -euo pipefail
cd "$(dirname "$0")/.."
export GOFLAGS="${GOFLAGS:-} -tags=leanudp"

coap=(
  TestRepeatedRequestHasOneEffect
  TestDuplicateWhileHandlerRuns
  TestLateDuplicateHasNoEffect
  TestRequestsOverLossyNetwork
  TestRequestsDroppedOnFullQueue
  TestPingGetsReset
  TestMulticastRequestIsIgnored
  TestLargeUDPDatagram
  TestNoConnectionLimit
  TestDTLSTokenTakesNoUDPConnection
  TestBroadcastRequestIsIgnored
  TestFirstDatagramFromAddress
  TestMalformedCONGetsReset
  TestMalformedDatagramKeepsPeer
  TestIdleUDPPeers
  TestOneDeviceOnTwoServerAddresses
  TestReplySourceAddress
  TestPeerLimitCountsUnfinishedRegisters
  TestPeerLimitTwoEndpointsOnOneAddress
  TestPeerLimitAfterDeregister
  TestRegisterFromManyAddresses
  TestPeerLimitSparesBusyPeers
  TestAddressSpray
  TestBusyDevicesDoNotSlowOthers
  TestSlowLookupsDoNotBlockRegisteredDevices
  TestSlowAdmissionDoesNotBlockRegisteredDevices
  TestUDPShutdownUnderLoad
  TestPlainRequestsForOSCOREEndpoint
  TestOSCOREInvalidStoredContextRejectsPlainRegister
  TestOSCOREFailedLookupAnswersUnavailable
  TestBusyNameDoesNotDelayOtherRegisters
  TestBusyLocationDoesNotDelayOtherUpdates
  TestConcurrentRegisters
  TestUDPTransportInUse
  TestClassify
  TestRequestFrom
  TestLean.*
)
server=(
  TestRegisterRejectsBadParameters
  TestRegisterVersions
  TestUpdate
  TestNoSecAddressChange
  TestRegisterForbidden
  TestProfileIDs
  TestSpecExampleFlow
  TestRevokedPeerRegisterAndUpdateForbidden
  TestImplicitDeregistration
  TestRegisterBurstAndURNs
  TestSend
  TestRegisterContextAcrossMessageIDs
  TestStoreOutageAnswersUnavailable
  TestSecurityOutageAnswersUnavailable
  TestRegisteredCountsRegistrations
  TestReplacedSessionIsNotRegistered
  TestUpdateMovesSession
  TestRegisterAllParameters
  TestReRegisterReplaces
  TestLifetimeExpiry
  TestDeregister
)
daemon=(
  TestUDPTransportFlag
  TestMaxUnregisteredPeersFlag
  TestCoAPInboundRetransmissionMetrics
)

# run <package> <test>...: fails if a test does not exist, so that renaming one
# does not drop it from the list.
run() {
  local pkg=$1 all t
  shift
  all=$(go test -list . "$pkg")
  for t in "$@"; do
    grep -qxE "$t" <<<"$all" || { echo "no test $t in $pkg" >&2; exit 1; }
  done
  go test "${args[@]}" -run "^($(IFS='|'; echo "$*"))\$" "$pkg"
}

args=("$@")
[[ $# -gt 0 ]] || args=(-race -count=1)
go test "${args[@]}" ./internal/coapudp
run ./transport/coap "${coap[@]}"
run ./server "${server[@]}"
run ./cmd/lwm2md "${daemon[@]}"
