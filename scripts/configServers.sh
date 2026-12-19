#!/bin/bash
set -x
set -euo pipefail

# Configure netdevsim interface pairs connected with direct links.
# The servers (kind worker containers) are connected directly to each other,
# without any switch in between. PTP frames are exchanged over the direct
# links only, so every clock pair that needs to communicate (GM to slave,
# BC master port to downstream slave, ...) must share a link.
#
# Topology (see test/README.md):
#   server 1 (kind-netdevsim-worker):   nic1 = ens1f0, ens1f1, ens1f2  nic2 = ens2f0, ens2f1
#   server 2 (kind-netdevsim-worker2):  nic1 = ens3f0, ens3f1  nic2 = ens4f0, ens4f1
#   server 3 (kind-netdevsim-worker3):  nic1 = ens5f0  nic2 = ens6f0  nic3 = ens7f0, ens7f1, ens7f2
#
# Links:
#   server1.ens1f0 <--> server2.ens3f0  (GM <-> BC1 slave / OC slave)
#   server1.ens2f0 <--> server2.ens3f1  (GM <-> BC2 slave)
#   server1.ens1f1 <--> server3.ens5f0  (BC1 master <-> downstream slave 1)
#   server1.ens2f1 <--> server3.ens6f0  (BC2 master <-> downstream slave 2)
#   server2.ens4f0 <--> server3.ens7f0  (GM <-> dual follower port 0)
#   server2.ens4f1 <--> server3.ens7f1  (GM <-> dual follower port 1)
#   server1.ens1f2 <--> server3.ens7f2  (T-BC third WPC port; receiver + 2 transmitters)

# Detect platform architecture and set PCI address prefix
ARCH=$(uname -m)
BUS_NR=$(cat /sys/module/netdevsim/parameters/pci_bus_nr 2>/dev/null || echo 31)
if [[ "$ARCH" == "x86_64" ]]; then
    DOMAIN="0000"
elif [[ "$ARCH" == "aarch64" ]]; then
    DOMAIN="0001"
else
    echo "Unsupported architecture: $ARCH"
    exit 1
fi
PCI_PREFIX=$(printf "%s:%02x" "$DOMAIN" "$BUS_NR")

echo "Detected architecture: $ARCH, using PCI prefix: $PCI_PREFIX"

# Configure netdevsim interface pairs connected with a direct link (ptp1 <----> ptp1)
# ./configpair.sh <port1 id> <port2 id> <if1> <if2> <clk1> <clk2> \
#   <container1> <container2> <pci1> <pci2> [wpc]
#   wpc=1 enables DPLL + GNSS emulation on the port1 NIC (WPC NIC).

# TODO: netdevsim needs to implement real PCI address, right now we are reusing the address of existing devices

# Per-NIC E810 clock identity: EUI-64 of the first port MAC, shared by every
# port of the NIC (a real NIC has one clock identity and one DPLL).
CLKID_W1_NIC1=$((0x001122fffe330102))
CLKID_W1_NIC2=$((0x001122fffe330304))
CLKID_W2_NIC1=$((0x001122fffe330201))
CLKID_W2_NIC2=$((0x001122fffe33090a))
CLKID_W3_NIC1=$((0x001122fffe330506))
CLKID_W3_NIC2=$((0x001122fffe330807))
CLKID_W3_NIC3=$((0x001122fffe330a09))

  # T-BC scenario: the current WPC T-GM lives on worker2 (different node,
  # same LAN as the CUT receiver), and the CUT is a 3-port WPC NIC on worker.
  # Only one port per WPC NIC gets wpc=1 (one DPLL/GNSS per logical clock);
  # the other ports share the PHC and are marked WPC by the L2 overlay.
  #
  # Server 2 nic 1 (WPC T-GM anchor) <-> Server 1 nic 1 port 0 (receiver)
  ./configpair.sh 2 1 ens3f0 ens1f0 3 1 kind-netdevsim-worker2 kind-netdevsim-worker ${PCI_PREFIX}:03.0 ${PCI_PREFIX}:01.0 1 $CLKID_W2_NIC1 $CLKID_W1_NIC1
  # Server 1 nic 2 port 0 <-> Server 2 nic 1 port 1 (T-GM sibling)
  ./configpair.sh 3 4 ens2f0 ens3f1 2 3 kind-netdevsim-worker kind-netdevsim-worker2 ${PCI_PREFIX}:02.0 ${PCI_PREFIX}:03.1 0 $CLKID_W1_NIC2 $CLKID_W2_NIC1
  # Server 1 nic 1 port 1 (CUT WPC DPLL) <-> Server 3 nic 1
  ./configpair.sh 5 6 ens1f1 ens5f0 1 5 kind-netdevsim-worker kind-netdevsim-worker3 ${PCI_PREFIX}:01.1 ${PCI_PREFIX}:05.0 1 $CLKID_W1_NIC1 $CLKID_W3_NIC1
  # Server 1 nic 2 port 1 <-> Server 3 nic 2
  ./configpair.sh 7 8 ens2f1 ens6f0 2 6 kind-netdevsim-worker kind-netdevsim-worker3 ${PCI_PREFIX}:02.1 ${PCI_PREFIX}:06.0 0 $CLKID_W1_NIC2 $CLKID_W3_NIC2
  # Server 2 nic 2 (both ports share clock 4) <-> Server 3 nic 3
  ./configpair.sh 9 10 ens4f0 ens7f0 4 7 kind-netdevsim-worker2 kind-netdevsim-worker3 ${PCI_PREFIX}:04.0 ${PCI_PREFIX}:07.0 0 $CLKID_W2_NIC2 $CLKID_W3_NIC3
  ./configpair.sh 11 12 ens4f1 ens7f1 4 7 kind-netdevsim-worker2 kind-netdevsim-worker3 ${PCI_PREFIX}:04.1 ${PCI_PREFIX}:07.1 0 $CLKID_W2_NIC2 $CLKID_W3_NIC3
  # Server 1 nic 1 third port (same PHC as the receiver/transmitters)
  ./configpair.sh 13 14 ens1f2 ens7f2 1 7 kind-netdevsim-worker kind-netdevsim-worker3 ${PCI_PREFIX}:01.2 ${PCI_PREFIX}:07.2 0 $CLKID_W1_NIC1 $CLKID_W3_NIC3
