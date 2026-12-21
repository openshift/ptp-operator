
# Conformance tests

## Prerequisite(s)

Install Ginkgo v2 CLI following the [Migration Guide](https://onsi.github.io/ginkgo/MIGRATING_TO_V2)

## Running the tests
To run the conformance tests, first set the following environment variables:
- **PTP_LOG_LEVEL**: sets the log level (defaults to info), valid values are:  trace, debug, info, warn, error, fatal, panic
- **KUBECONFIG**: this is the path to the openshift kubeconfig
- **PTP_TEST_MODE**: this is the desired mode to run the tests. Choose between: Discovery, OC, DualFollower, BC, DualNICBC, DualNICBCHA, TGM, TGMOC, TGMBC, and TBC. See below for an explanation for each mode.
- **DISCOVERY_MODE**: This is a legacy option and is equivalent to setting "Discovery" option in the PTP_TEST_MODE environment variable
- **ENABLE_TEST_CASE**: This is an option to run the long running tests separated by comma. For example, to run reboot test, `ENABLE_TEST_CASE=reboot` shall be used.
- **SKIP_INTERFACES**: passes a list of interfaces to be skipped in the form "eno1,ens2f1" `SKIP_INTERFACES="eno1,ens2f1"`. These interfaces are excluded from L2 discovery and any solver solutions containing them are also discarded.
- **KEEP_PTPCONFIG**: if set to true, the test script will not delete the ptpconfig it automatically created. If set to false, it will delete them. The ptpconfigs are deleted by default. For instance `KEEP_PTPCONFIG=true`
- **MAX_OFFSET_IN_NS**: maximum offset in nanoseconds between a master and a slave clock when testing clock accuracy. Also used as LocalMaxHoldoverOffset for E810 plugin. Default is 100
- **MIN_OFFSET_IN_NS**: minimum offset in nanoseconds between a master and a slave clock when testing clock accuracy. Default is -100
- **MAX_IN_SPEC_OFFSET_NS**: maximum in-spec offset in nanoseconds for E810 plugin holdover specification threshold. Default is 100
- **ENABLE_PTP_EVENT**: enable event-based tests (required for OsClockSyncStateChange consumer assertions; CLOCK_REALTIME metric asserts still run without it).
- **EVENT_API_VERSION**: passes the default REST-API version for the event-based tests. Set this to "2.0" for 4.16+ PUT, "1.0" for 4.15 and earlier. If this is not set, default value "2.0" is used.
- **ENABLE_V1_REGRESSION**: enable V1 regression for event-based tests. For 4.16 and 4.17, event-based tests will be repeated the second time with v1 REST-API. These tests are marked with "v1 regression".
- **ENABLE_EVENT_AUTH**: when set to `true`, the event consumer is deployed with mTLS certificates, auth config, and a projected ServiceAccount token so it communicates with the publisher over HTTPS. The PTP operator must also be deployed with `make deploy ENABLE_EVENT_AUTH=true` (see `docs/secure-event-api.md`). The tests verify subscription creation, CurrentState retrieval, authenticated callback receipt, and that the publisher rejects unauthenticated requests. Unset or `false` preserves plaintext behaviour. For openshift/release jobs, set `ENABLE_EVENT_AUTH=true` on both the operator deployment and the test runner environment.
- **CONSUMER_IMG**: full image URL for the cloud-event-consumer. The netdevsim CI builds it from [redhat-cne/event-consumer](https://github.com/redhat-cne/event-consumer) source; use this variable when running tests outside CI. Defaults to `quay.io/redhat-cne/cloud-event-consumer:latest`.
- **EVENT_CONSUMER_REF**: git ref (branch or tag) of redhat-cne/event-consumer to build in the netdevsim CI (default: `main`). Only used by `run-on-vm.sh`.
- **EXTERNAL_GM**: enables external grandmaster scenarios
- **PTP_TEST_CONFIG_FILE**: configuration file to set for instance min/max offsets in ptpconfig. Example is at[link](test/conformance/config/ptptestconfig.yaml)
- **COLLECT_POD_LOGS**: enable automatic collection of raw container logs during test execution (default: false). See [Pod Log Collection](#pod-log-collection) section for details.
- **LOG_ARTIFACTS_DIR**: directory where log files are stored (default: /tmp/ptp-logs)
- **LOG_TEST_MARKERS**: enable test boundary markers in log files (default: false)

Then run the following command:
```
make functests
```
So for instance to run in discovery mode the command line could look like this:
```
KUBECONFIG="/home/user/.kube/config" PTP_TEST_MODE=Discovery make functests
```

To exercise BC reverse-sync `os-clock-sync-state` FREERUN (serial outage recovery test) with events:
```bash
KUBECONFIG="/home/user/.kube/config" PTP_TEST_MODE=BC ENABLE_PTP_EVENT=true SKIP_INTERFACES="eno1,ens2f1" make functests
```
(`DualNICBC` is also valid; DualNICBCHA is skipped for this It. Needs a cloud-event-proxy build with reverse-sync FREERUN detection.
On Kind/netdevsim this It runs when VRT is present (`run-tests.sh` sets `DisableAllSlaveRTUpdate: false` if `DKMS_MODE=true` or VRT device files already exist); otherwise it skips because `-a -r` is stripped and workers share host `CLOCK_REALTIME`.)

To run all the tests
```
KUBECONFIG="/home/usr/.kube/config" ENABLE_TEST_CASE=reboot PTP_TEST_MODE=Discovery make functests
```

To run all the tests with a container:
```
docker run -e PTP_TEST_MODE=<TEST MODE> -e ENABLE_TEST_CASE=<EXTRA TEST CASES> -v <KUBECONFIG PATH>:/tmp/config:Z -v <OUTPUT DIRECTORY PATH>:/output:Z <IMAGE>
```
for example:
```
docker run -e PTP_TEST_MODE=OC -e ENABLE_TEST_CASE=reboot -v /home/usr/.kube/config.3nodes:/tmp/config:Z -v .:/output:Z quay.io/redhat-cne/ptp-operator-test:latest
```

## Pod Log Collection

The test suite can automatically collect raw container logs from `ptp-operator`, `linuxptp-daemon-container`, and `cloud-event-proxy` containers during test execution. Logs are continuously streamed and captured even when pods restart or are deleted.

### Configuration

- **COLLECT_POD_LOGS**: Set to `true` to enable log collection (default: `false`)
- **LOG_ARTIFACTS_DIR**: Directory where logs are stored (default: `/tmp/ptp-logs`)
- **LOG_TEST_MARKERS**: Set to `true` to add test boundary markers in log files (default: `false`)

### Log File Structure

Logs are organized by test suite (serial/parallel) in separate directories:
```
<LOG_ARTIFACTS_DIR>/
├── serial/
│   ├── serial_ptp-operator-<hash>_ptp-operator.log
│   ├── serial_linuxptp-daemon-<node>_linuxptp-daemon-container.log
│   └── serial_linuxptp-daemon-<node>_cloud-event-proxy.log
└── parallel/
    └── parallel_ptp-operator-<hash>_ptp-operator.log
```

Each `linuxptp-daemon` pod gets separate log files per container.

### Usage

**Basic usage:**
```bash
export COLLECT_POD_LOGS=true
make functests
```

**With test markers:**
```bash
export COLLECT_POD_LOGS=true
export LOG_TEST_MARKERS=true
make functests
```

When markers are enabled, log files include formatted timestamps and markers to indicate test suite boundaries, individual test start/end, and pod restart events.

## Run SOAK test

Soak tests are configurable through the test configuration file as YAML file stored at location `test/conformance/config/ptptestconfig.yaml`. These tests run in parallel.

Manually the config can be passed also with the environment parameter (with absolute path of the config file) this way.
```
  PTP_TEST_CONFIG_FILE=ptptestconfig.yaml make functests
```

`global` field `enablecontinuous` controls whether the parallel test suite would execute or not.
Each test can be configured separately and can be enabled or disabled, however `enablecontinuous` field overrides that configuration.

### Event monitoring: OS Clock state monitoring
This test monitors the state of the os clock synchronized by the clock under test using the PTP fast event framework.
The following parameters in the PTP test config file (PTP_TEST_CONFIG_FILE=ptptestconfig.yaml) customize this test:
- setting the min and max os clock offsets. Dipping below the min offset or juimping above the max offset should trigger a FREERUN event. Staying between min and max offset should trigger a LOCKED event to be sent:
```
global:
 maxoffset: 500
 minoffset: -500
```

- The `slave_clock_sync` section configures the test enable status (enable), duration (duration field) and max tolerated number of loss of sync (failure_threshold)
```
  slave_clock_sync:
    spec:
      enable: true
      duration: 5
      failure_threshold: 10
    desc: "The test measures number of PTP time sync faults, and fails if >0"
```
The test suite deploys a ptp events consumer sidecar to test events

### Cpu Usage test case configuration
The CPU usage test case will run for the "duration" minutes or until a number (`failure_threshold`) of cpu usage threshold has been reached.
These are the parameters that can be configured for the cpu usage soak test case:
```
  cpu_utilization:
    spec:
      enable: true
      duration: 60
      failure_threshold: 3
      custom_params:
        prometheus_rate_time_window: "60s"
        node:
          cpu_threshold_mcores: 100
        pod:
          - pod_type: "ptp-operator"
            cpu_threshold_mcores: 60

          - pod_type: "linuxptp-daemon"
            cpu_threshold_mcores: 10

          - pod_type: "linuxptp-daemon"
            container: "cloud-event-proxy"
            cpu_threshold_mcores: 30
```
`<pod-type>` must be either `"ptp-operator"` or `"linuxptp-daemon"`, and at least one of "node" or "pod" cpu thresholds must be configured, but it's also possible to set both.
+ `prometheus_rate_time_window` is a string with a duration for the prometheus' rate function. Examples: "60s", "1m30s", "5m"...
+ `node` allows to set the maximum cpu usage for all ptp pods deployed on each node.
+ `pod` allows two types of configs:
  - If no "container" is set, the threshold applies to the sum of the cpu usage of all the containers of each pod of that type.
  - If "container" is set, the cpu threshold will be applied only for that specific container on each pod (type). The other containers' cpu usage of that pod type will be ignored/won't be checked.

It's important to note that there's no way to target individual pods here, so these thresholds will apply to every pod/container of that type deployed in the cluster.
This means that if there are two ptp-capable nodes in the cluster, there will be one pod of the linuxptp-daemon on each. Thus, the threshold (30mC) for the "cloud-event-proxy" will apply to that container on both pods.

Config examples:

Example 1: The sum of cpu usages of all ptp pods deployed on each node must be lower than 100mC during 60 minutes. Test case fails if the cpu usage threshold has been reached/surpassed 3 times.
```
  cpu_utilization:
    spec:
      enable: true
      duration: 60
      failure_threshold: 3
      custom_params:
        prometheus_rate_time_window: "60s"
        node:
          cpu_threshold_mcores: 100
```

Example 2: The sum of cpu usage of all the containers of the ptp-linuxptp-daemon pod should be lower than 80mC. The ptp-operator pod cpu usage is ignored. There's no check of per-node cpu usage either.
```
  cpu_utilization:
    spec:
      enable: true
      duration: 60
      failure_threshold: 3
      custom_params:
        prometheus_rate_time_window: "60s"
        pod:
          - pod_type: "linuxptp-daemon"
            cpu_threshold_mcores: 80
```

Example 3: On each ptp-linuxptp-daemon pod deployed in the cluster, the cpu usage of the cloud-event-proxy and linuxptp-daemon-container containers must be lower than 30 and 40 respectively.
```
  cpu_utilization:
    spec:
      enable: true
      duration: 60
      failure_threshold: 3
      custom_params:
        prometheus_rate_time_window: "60s"
        pod:
          - pod_type: "linuxptp-daemon"
            container: "cloud-event-proxy"
            cpu_threshold_mcores: 30
          - pod_type: "linuxptp-daemon"
            container: "linuxptp-daemon-container"
            cpu_threshold_mcores: 40
```

Example 4: All possible combinations.
Max cpu usage per node: 100mC
Max cpu usage for the ptp-operator's pod: 30mC
Max cpu usage for the linuxptp-daemon pod: 80mC
Max cpu usage for the cloud-event-proxy on each linuxptp-daemon pod: 30mC
Max cpu usage for the linuxptp-daemon-container on each linuxptp-daemon pod: 40mC
```
  cpu_utilization:
    spec:
      enable: true
      duration: 60
      failure_threshold: 3
      custom_params:
        prometheus_rate_time_window: "60s"
        node:
          cpu_threshold_mcores: 100
        pod:
          - pod_type: "ptp-operator"
            cpu_threshold_mcores: 30

          - pod_type: "linuxptp-daemon"
            cpu_threshold_mcores: 80

          - pod_type: "linuxptp-daemon"
            container: "cloud-event-proxy"
            cpu_threshold_mcores: 30

          - pod_type: "linuxptp-daemon"
            container: "linuxptp-daemon-container"
            cpu_threshold_mcores: 40
```
## Labelling test nodes manually in discovery mode
In Discovery mode, the node holding the clock under test is indicated via a label
To indicate a node with a BC configuration, label it with
```
 oc label  node <nodename>    ptp/clock-under-test=""
```
In addition to the label, a valid user provided ptpconfig must be present corresponding to the labeled node

example BC ptp config:
```yaml
apiVersion: ptp.openshift.io/v1
kind: PtpConfig
metadata:
  managedFields:
  - apiVersion: ptp.openshift.io/v1
    fieldsType: FieldsV1
    fieldsV1:
      f:spec:
        .: {}
        f:profile: {}
        f:recommend: {}
    manager: __debug_bin
    operation: Update
    time: "2022-06-13T22:27:54Z"
  name: test-bc-master
  namespace: openshift-ptp
spec:
  profile:
  - name: test-bc-master
    phc2sysOpts: -a -r
    ptp4lConf: |-
      [global]
      ptp_dst_mac 01:1B:19:00:00:00
      p2p_dst_mac 01:80:C2:00:00:0E
      domainNumber 24
      logging_level 7
      boundary_clock_jbod 1
      [ens2f0]
      masterOnly 0
      [ens2f1]
      masterOnly 1
    ptp4lOpts: "-2"
    ptpSchedulingPolicy: SCHED_OTHER
    ptpSchedulingPriority: 65
  recommend:
  - match:
    - nodeLabel: ptp/clock-under-test
    priority: 5
    profile: test-bc-master

```
## PTP test modes
The type of clock to test is indicated by selecting a PTP test mode. The mode selection also determines which test are executed.
### Discovery mode
This mode assumes that one or more valid ptpconfig objects are configured in the openshift-ptp namespace. The test parses the ptpconfig objects and labels to automatically determines the type of clock to test. Currently able to detect OC, BC and Dual NIC BC configurations. GrandMasters or Boundary clock slaves are not detected.

In Discovery mode, no auto-configuration is performed and no clocks are created. The existing clocks are just tested.
### Auto-Configured modes
The following modes need a multinode or single node cluster to run:
- with a multi-node cluster, One node is selected to act as a Master. Another node is selected to act as a slave Ordinary clock. The test suite uses the L2 discovery mechanism to discover the cluster connectivity and create a graph of the network. The graph is resolved to find the best OC, or BC configuration.
- with a single node cluster, the L2 mechanism instead reports interfaces on which PTP ethernet frames are received. The PTP frames received are assumed to be from ax external Grand master. The test suite uses one of the interfaces identified as receiving ptp GM frames and create the ordinary or boundary clock with it.

#### OC
The OC configurations includes a grandmaster providing a clock signal to a slave ordinary clock. See diagram below:

![multi_oc](doc/multi_oc.svg)

In the simulated CI cluster (direct server-to-server connections), the OC scenario resolves for example as:

![scenario-oc](doc/scenario-oc.svg)

#### Dual Follower
The Dual Follower configuration includes a grand master providing a clock signal to 2 port belonging to the same NIC. One port is in LISTENING state while the other is in SLAVE state. If the SLAVE port looses the grandmaster signal, the LISTENING port transitions to SLAVE.
The grand master needs 2 ports, each directly connected to one of the follower ports. When running the test in a cluster with at least 2 nodes, one acting as a 2-port grand master (both ports on the same NIC) and one with a dual port NIC acting as the follower, the following local GM configuration could be resolved for testing:

![dual-follower-local-gm](doc/dual-follower-local-gm.svg)

If there is a NIC with 2 port available and receiving ptp frames the following external GM configuration could be resolved for testing:

![dual-follower-ext-gm](doc/dual-follower-ext-gm.svg)

In the simulated CI cluster, the dual follower scenario resolves for example as:

![scenario-dualfollower](doc/scenario-dualfollower.svg)

#### BC
Several boundary clock scenarios are possible, dependent on minimum hardware configuration.
In the optimal scenario, the openshift cluster needs to be at least connected to 2 separate LANs. Each LAN can be a direct point-to-point connection or realized with the help of VLANs or other technologies. The following configuration is tested if 2 LANs are detected in the cluster. Note that the cluster needs to have at least one NIC which ports are connected on the 2 separate LANs, as shown below:

![multi_bc_with_slave](doc/multi_bc_with_slave.svg)

If not enough resources are available for downstream slaves, the following configuration is tested. In this case, the synchronization of the slave ordinary clocks cannot be tested. The grandmaster must be on the BC slave port's LAN so that PTP sync works over a direct connection (or a plain, non-BC switch):

![multi_bc](doc/multi_bc.svg)

In the simulated CI cluster, the BC scenario resolves for example as (GM: worker2, BC: worker, downstream slave: worker3):

![scenario-bc](doc/scenario-bc.svg)

#### DualNICBC

Several dual NIC boundary clock scenarios are possible, dependent on minimum hardware configuration.
In the optimal scenario, the openshift cluster needs to be at least connected to 3 separate LANs (each a direct point-to-point connection, or realized with VLANs or other technologies), and the grandmaster needs 2 ports on the same NIC — each directly connected to one of the BC slave ports. The following configuration is tested if 3 LANs are detected in the cluster.

![multi_dnbc_with_slaves](doc/multi_dnbc_with_slaves.svg)

If not enough resources are available for downstream slaves, the following configuration is tested. In this case, the synchronization of the slave ordinary clocks cannot be tested. The grandmaster still needs 2 ports, each directly connected to one BC slave port:

![multi_dnbc](doc/multi_dnbc.svg)

In the simulated CI cluster, the DualNICBC scenario resolves for example as (2-port GM: worker2, BCs: worker, downstream slaves: worker3):

![scenario-dualnicbc](doc/scenario-dualnicbc.svg)

#### DualNICBC HA

This mode allows same scenarios as DualNIC BC and will run all of its test cases, but it will create three PtpConfig resources: two for the BCs, with ptp4l config only, and [a third one with just phc2sys config](../README.md#ptpconfig-to-enable-high-availability-for-phc2sys-by-adding-profiles-of-ptp4l-enabled-configs-under-haprofiles) using the ptp4l profiles as HA profiles. Thus, if the primary slave interface/link for the primary BC fails, phc2sys will switch to the secondary BC slave interface as time source for the system clock. In this case, apart from syncing the system clock, the secondary BC's PHC will also sync the primary BC's PHC while its slave interface is down.

In the simulated CI cluster, the DualNICBCHA scenario uses the same port placement as DualNICBC (links L1–L4) plus the phc2sys HA profile:

![scenario-dualnicbcha](doc/scenario-dualnicbcha.svg)

##### Both BCs are syncing their PHCs, but primary BC is selected to sync the system clock

![dualnicbc-ha-primary-bc-selected](doc/dualnic-bc-ha-primary-bc-selected.svg)

##### Primary BC is down: system clock and both PHCs are synced by the slave interface of the secondary BC.

![dualnicbc-ha-primary-bc-selected](doc/dualnic-bc-ha-secondary-bc-selected.svg)

#### TGM (Telecom Grandmaster / T-GM)

The TGM configuration exercises a Westport Channel (E810-XXVDA4T) telecom grandmaster: GNSS feeds `ts2phc`, which disciplines the NIC PHC; two ports on the same WPC NIC act as PTP masters (`PTP_TEST_MODE=TGM`, PtpConfig `test-wpc-grandmaster`). The L2 solver requires a WPC NIC with a connected GNSS device (`StepIsWPCNic` + `HasGNSSDevice`) and a second port on that same NIC (`GrandmasterSibling`):

![multi_tgm](doc/multi_tgm.svg)

**Supported in the netdevsim / Kind simulator** via `gnss-sim` and `wpc=1` netdevsim devices (see [Netdevsim PTP simulation internals](#netdevsim-ptp-simulation-internals)). `run-tests.sh` deploys gnss-sim automatically when a Kind netdevsim cluster is detected and `--mode` includes `tgm`/`tgmoc`/`tgmbc`/`tbc` (`GNSS_SIM_DEPLOY=auto`). On baremetal, leave simulation off (default) so real GNSS/WPC hardware is used; set `GNSS_SIM_DEPLOY=on` to force the simulator. Illustrative Kind role placement:

![scenario-tgm](doc/scenario-tgm.svg)

On the ptpcimno lab (verified via NodePtpDevice + `/dev/gnss0`), WPC+GNSS is present on **cnfdf31 NIC4 ens4\*** (GNSS on `ens4f0`) and **cnfdf32 NIC6 ens7\*** (GNSS on `ens7f0`). **cnfdf30 has only E810-XXVDA4 (no WPC/GNSS).** TGM fits the existing L1–L6 direct cabling (no inter-node link required for the clock under test); see `ptpcimno-topology-direct.drawio` page **TGM**.

#### TGMOC (T-GM + Ordinary Clock)

TGMOC places a WPC T-GM as the grandmaster and a downstream ordinary clock as the clock under test (`PTP_TEST_MODE=TGMOC`). Solver algo `TGMOC` requires WPC+GNSS on the GM ports (`Grandmaster` + `GrandmasterSibling` on the same NIC) and an OC slave on the same LAN but a different node (so priority-override tests cannot wipe the GM):

![multi_tgmoc](doc/multi_tgmoc.svg)

In Kind/netdevsim this resolves for example as (OC clock under test: worker.ens1f0, WPC T-GM: worker2.ens3f0/ens3f1 + GNSS):

![scenario-tgmoc](doc/scenario-tgmoc.svg)

#### TGMBC (T-GM + Boundary Clock)

TGMBC places a WPC T-GM as the grandmaster and a boundary clock as the clock under test (`PTP_TEST_MODE=TGMBC`). Solver algos `TGMBC` / `TGMBCWithSlaves` require WPC+GNSS GM ports, a BC slave on the GM LAN (different node), a BC master on the same NIC as the BC slave, and optionally a downstream OC on the BC master LAN (not on the GNSS GM node):

![multi_tgmbc](doc/multi_tgmbc.svg)

In Kind/netdevsim this resolves for example as (BC clock under test: worker nic1, WPC T-GM: worker2.ens3f0/ens3f1 + GNSS, optional OC: worker3.ens5f0). Cascading holdover tests assert GM and BC clock-class / `clock_state` through GNSS loss and recovery:

![scenario-tgmbc](doc/scenario-tgmbc.svg)

#### TBC (Telecom Boundary Clock / T-BC)

The TBC configuration exercises a Westport Channel telecom boundary clock: one receiver and two transmitters on the same WPC NIC. In CI the upstream grandmaster is the TGM (`test-wpc-grandmaster`, WPC T-GM) on `worker2` (`PTP_TEST_MODE=TBC`); an external GM can be used instead (`EXTERNAL_GM=true`, solver `TBCExtGM`). Auto-config creates PtpConfig `test-wpc-tbc` (profiles `tbc-tr` / `tbc-tt` plus `ts2phc` and E810 interconnections) and `test-wpc-grandmaster` for the WPC T-GM on a different node. Downstream-slave solver variants (`TBCWithSlaves*`) exist but are not selected by the current deploy path.

Local GM constraints (algo `TBC`):

![multi_tbc](doc/multi_tbc.svg)

External GM constraints (algo `TBCExtGM`, `EXTERNAL_GM=true`):

![multi_tbc_extgm](doc/multi_tbc_extgm.svg)

**Supported in the netdevsim / Kind simulator** with the current WPC T-GM placement: the clock under test is a 3-port WPC NIC on `worker` (`ens1f0` receiver, `ens1f1` DPLL, `ens1f2` transmitter) and the upstream grandmaster is the TGM (`test-wpc-grandmaster`) on the WPC NIC on `worker2` (`ens3f0` anchor + `ens3f1` sibling, GNSS from `gnss-sim`). Every WPC NIC gets its own DPLL/GNSS keyed by its E810 EUI-64 clock identity (clock-under-test NIC `001122.fffe.330102`, GM NIC `001122.fffe.330201`), and all ports of a NIC share that identity/PHC. `run-tests.sh` deploys gnss-sim for `tbc`, exports the WPC/GNSS overlay, and relaxes the T-BC in-sync threshold to 500 ns for simulated link jitter (hardware keeps 10 ns). The existing T-BC serial specs run unchanged, including announced `grandmasterIdentity` and the holdover/outage checks. The suite accepts lab transients (248 instead of 135, or 135 persisting after the holdover timeout instead of 165/248), so a pass does not prove the full 6 → 135 → 165 → 248 → 6 sequence. The DPLL phase loop itself is idealized (reported phase offset is 0); see [T-BC emulation boundary](#t-bc-emulation-boundary-netdevsim) for the emulation boundary. Illustrative role placement:

![scenario-tbc](doc/scenario-tbc.svg)

On ptpcimno, local-GM TBC needs the 3-port WPC on **cnfdf31 NIC4** as clock under test and the WPC+GNSS on **cnfdf32 NIC6** as local GM. **L1–L6 do not connect those two WPC NICs** (L3/L4 touch WPC ports but peer non-WPC NICs), so TBC is **not** satisfied by the same direct connections alone — add **L7 `cnfdf31.ens4f1 ↔ cnfdf32.ens7f2`** (spare WPC ports). See `ptpcimno-topology-direct.drawio` page **TBC**.

#### T-BC emulation boundary (netdevsim)

This section describes how the Telecom Boundary Clock scenario runs on the
netdevsim / Kind simulator and where the emulation boundary is.

##### Topology

T-BC uses the same single CI topology as the T-GM modes. The current WPC
T-GM is on `worker2`; the clock under test is the 3-port WPC NIC on
`worker`:

| Role | Node | Ports | Clock identity |
|------|------|-------|----------------|
| T-BC clock under test (`test-wpc-tbc`) | `kind-netdevsim-worker` | `ens1f0` receiver (`tbc-tr`), `ens1f1` DPLL, `ens1f2` transmitter (`tbc-tt`) | `001122.fffe.330102` |
| TGM / WPC T-GM (`test-wpc-grandmaster`) | `kind-netdevsim-worker2` | `ens3f0` anchor + GNSS, `ens3f1` sibling | `001122.fffe.330201` |

Links used by T-BC:

- `L1` `worker.ens1f0` ↔ `worker2.ens3f0` — T-GM anchor ↔ clock-under-test receiver
- `L2` `worker.ens2f0` ↔ `worker2.ens3f1` — T-GM sibling
- `L3` `worker.ens1f1` ↔ `worker3.ens5f0` — clock-under-test DPLL/transmitter 1
- `L7` `worker.ens1f2` ↔ `worker3.ens7f2` — clock-under-test transmitter 2

All ports of one netdevsim NIC share one PHC (the `clk` id passed to
`configpair.sh`). The WPC NICs also share one E810 clock identity,
passed as the new optional `hw_clock_id` field of `new_device`; the fake
PCI DSN exposes it and the DPLL reports it as its `clock_id`. This is
what lets the daemon resolve `clockId[<leading interface>]` and match it
to the DPLL, and what makes the announced `grandmasterIdentity` equal the
MAC-derived `001122.fffe.330102`.

Only one port per WPC NIC has `wpc=1` (the DPLL/GNSS instance). The other
ports share the PHC and identity, as on a real multi-port E810. Multiple
WPC NICs can coexist because each DPLL/DSN is keyed by its own identity —
the T-GM and the T-BC clock under test are active at the same time.

##### What is emulated

- The E810 plugin pin graph: SDP20–23, PPS/EEC parents, C827 recovered
  clock pins, per-port RCLK pins, writable state/priority/direction/
  phase-adjust/frequency, PEROUT.
- GNSS: gnss-sim NMEA → `/dev/gnssN` → UBX NAV-STATUS/NAV-CLOCK with a
  shared ITOW, plus MON-HW/CFG responses so `ubxtool` initialization
  succeeds and the daemon learns the leading interface and GNSS state.
- DPLL/pin notifications on every set operation (in addition to the
  periodic dump), so the daemon re-syncs after a profile apply instead of
  reading a stale phase offset.
- The T-BC control plane: `tbc-tr`/`tbc-tt` profiles, `ts2phc`, E810
  interconnections, source qualification from real `ptp4l` offsets, and
  the clock-class state machine (6, 135, 165, 248).

##### What is not emulated

The DPLL does not implement a phase-locked loop. `phase_offset_get`
returns a stored value that stays `0`; GNSS fix only drives the lock
state machine (`LOCKED_HO_ACQ` → `HOLDOVER` → `FREERUN`, 30 s holdover
timer). As a result:

- the T-GM→DPLL phase recovery, pull-in and drift are idealized;
- out-of-spec holdover is not driven by real phase drift;
- SyncE and the physical 1PPS path are not modeled.

The T-BC tests verify the class transitions and events that the scenario
can observe (6 → 135 in holdover; 165 after the holdover timeout or 135
when no drift is seen; 248 in freerun; re-lock to 6), accepting lab
transients rather than requiring every step, using the daemon's state
changes rather than physical drift. Because the
virtual links jitter by ~50–150 ns, `run-tests.sh` sets
`PTP_TBC_IN_SYNC_CONDITION_THRESHOLD_NS=500` for netdevsim only; hardware
keeps the T-BC profile default of 10 ns.

#### External Grandmaster support

It is also possible to use an existing Grandmaster to synchronize clock to. This is specified by setting the EXTERNAL_GM environement variable. The PTP test mode is configured according to the following table:

| PTP_TEST_MODE      | EXTERNAL_GM | MODE |
| ----------- | ----------- |---------|
| OC      | false/not set       | OC + self configured GM |
| BC      | false/not set       | BC + self configured GM |
| Dual NIC BC      | false/not set       |  Dual NIC BC + self configured GM |
| OC      | true       | OC + discovered External GM |
| BC      | true       | BC + discovered External GM |
| Dual NIC BC      | true       |  Dual NIC BC + discovered External GM |
| TGM      | false/not set       | WPC T-GM only (GNSS/ts2phc) |
| TGMOC      | false/not set       | WPC T-GM + downstream OC |
| TGMBC      | false/not set       | WPC T-GM + downstream BC (+ optional OC) |
| TBC      | false/not set       | T-BC + self configured local GM |
| TBC      | true       | T-BC + discovered External GM |
| Discovery     | true/false       | Discovered Clock + discovered External GM |

##### External GM and OC
![extgm_oc](doc/extgm_oc.svg)
##### External GM and BC
![extgm_bc_with_slaves](doc/extgm_bc_with_slaves.svg)

if not enough resources for slaves:

![extgm_bc](doc/extgm_bc.svg)

##### External GM and DualNIC BC
![extgm_dnbc_with_slaves](doc/extgm_dnbc_with_slaves.svg)

if not enough resources for slaves:

![extgm_dnbc](doc/extgm_dnbc.svg)


## Test mode discovery workflow
The Test mode discovery workflow is as follows:


 ![discovery_workflow](doc/ptptestconfig.svg)

 ### States
 - **Desired config**: the desired mode is selected at this point. The choices are Discovery, OC and BC.
 - **PTP configuration**: if OC, BC modes are selected, a valid default configuration is configured automatically. The output of the configuration is 1 or 2 ptpconfig objects in the openshift-ptp. If Discovery mode is selected, this configuration step is skipped.
 - **Discovery**: the ptpconfig installed in the openshift-ptp namespace are analysed to determine which type of clocks they represent, either OC, BC. This step is the same whether the configuration was configured by the test suite (OC, BC) or by the user (Discovery). If the ptpconfigs are valid and a type of clock can be determined successfully, then discovery is successful and the corresponding test are executed.
# Host based L2 discovery
The rapid discovery of L2 hosts is realized by probing the network with test Ethernet frames. See https://github.com/test-network-function/l2discovery

![L2topology](doc/l2topology.svg)

Each openshift node reports L2 connectivity with a JSON log as shown below. The Json represent a map ordered by ethertype -> local interface -> remote mac address. So for each local interface it lists the MAC addresses that are received per ethertype. We are using the "experimental" ethertype to generate the probe packets (0x88b5):

```json
{
  "88b5": {
    "eno5np0": {
      "Local": {
        "IfName": "eno5np0",
        "IfMac": {
          "Data": "F4:03:43:D1:70:A0"
        },
        "IfIndex": 2
      },
      "Remote": {
        "F4:03:43:D1:40:F0": true,
        "F4:03:43:D1:65:D0": true
      }
    },
    "eno6np1": {
      "Local": {
        "IfName": "eno6np1",
        "IfMac": {
          "Data": "F4:03:43:D1:70:A8"
        },
        "IfIndex": 4
      },
      "Remote": {
        "48:DF:37:BC:F0:E1": true,
        "48:DF:37:BC:F4:41": true,
        "F4:03:43:D1:40:F8": true,
        "F4:03:43:D1:65:D8": true
      }
    },
    "ens3f0": {
      "Local": {
        "IfName": "ens3f0",
        "IfMac": {
          "Data": "48:DF:37:BC:F1:64"
        },
        "IfIndex": 6
      },
      "Remote": {
        "48:DF:37:BC:F0:E0": true,
        "48:DF:37:BC:F4:40": true
      }
    },
    "ens3f1": {
      "Local": {
        "IfName": "ens3f1",
        "IfMac": {
          "Data": "48:DF:37:BC:F1:65"
        },
        "IfIndex": 8
      },
      "Remote": {
        "48:DF:37:BC:F0:E1": true,
        "48:DF:37:BC:F4:41": true,
        "F4:03:43:D1:40:F8": true,
        "F4:03:43:D1:65:D8": true
      }
    }
  }
}
```

## Solving Clock configuration from discovered L2 topology

To solve the problem of finding an optimal ptp configuration, we are using a homemade solver based on the backtracting algorithm modified to take into account multiple level of successive constraints

As an example, the representation of the algorithm to solve the BC configuration in a multinode scenario is the following:

![multi_bc](doc/multi_bc.svg)

Note the labels, p0, p1. These represent the interface number in the algorithm and also the step. in step 0, we can check constraints for interface p0 only. In step 1, we can check constraints for interfaces p0 and p1 if needed.
The representation in the code of the visual representation of the algorithm represented by the picture above is the following:

```
	BCAlgo := [][][]int{
		{{int(StepNil), 0, 0}},            //step nil
		{{int(StepSameNic), 2, 0, 1}},     //step0 checks that p0 and p1 are in the same NIC
		{{int(StepSameLan2), 2, 0, 2}},    //step1 checks that p0 (BC slave port) and p2 (grandmaster) are in the same LAN
	}
```

TGM / TGMOC / TGMBC and TBC follow the same pattern (see `multi_tgm.svg`, `multi_tgmoc.svg`, `multi_tgmbc.svg`, `multi_tbc.svg`, `multi_tbc_extgm.svg`):

```
	TGMAlgo := [][][]int{
		{{int(StepIsWPCNic), 1, 0}, {int(StepHasGNSSDevice), 1, 0}}, // p0: Grandmaster, WPC + GNSS
		{{int(StepIsWPCNic), 1, 1}, {int(StepSameNic), 2, 0, 1}},    // p1: GrandmasterSibling, WPC same NIC
	}

	TGMOCAlgo := [][][]int{
		{{int(StepIsWPCNic), 1, 0}, {int(StepHasGNSSDevice), 1, 0}}, // p0: WPC GM + GNSS
		{{int(StepIsWPCNic), 1, 1}, {int(StepSameNic), 2, 0, 1}},    // p1: WPC sibling
		{{int(StepSameLan2), 2, 0, 2}, {int(StepSameNode), 2, 0, 2, Negative}}, // p2: OC clock under test, same LAN, different node
	}

	TGMBCAlgo := [][][]int{
		{{int(StepIsWPCNic), 1, 0}, {int(StepHasGNSSDevice), 1, 0}}, // p0: WPC GM + GNSS
		{{int(StepIsWPCNic), 1, 1}, {int(StepSameNic), 2, 0, 1}},    // p1: WPC sibling
		{{int(StepSameLan2), 2, 0, 2}, {int(StepSameNode), 2, 0, 2, Negative}}, // p2: BC slave (clock under test), same LAN, different node
		{{int(StepSameNic), 2, 2, 3}},                               // p3: BC master same NIC as p2
	}

	TGMBCWithSlavesAlgo := [][][]int{
		// ...same steps as TGMBC, then:
		{{int(StepSameLan2), 2, 3, 4}, // p4: OC on BC master LAN
			{int(StepSameNic), 2, 0, 4, Negative},
			{int(StepSameLan2), 2, 0, 4, Negative},
			{int(StepSameNode), 2, 0, 4, Negative}}, // p4 must not share NIC/LAN/node with GNSS GM (p0)
	}

	TBCAlgo := [][][]int{
		{{int(StepIsWPCNic), 1, 0}},                              // p0: T-BC receiver on WPC
		{{int(StepSameNic), 2, 0, 1}},                             // p1: transmitter 1 same NIC
		{{int(StepSameNic), 2, 0, 2}},                             // p2: transmitter 2 same NIC
		{{int(StepSameLan2), 2, 0, 3}, {int(StepSameNode), 2, 0, 3, Negative}}, // p3: local software GM, same LAN, different node (not required to be WPC/GNSS)
	}
```

each step in the algorithm means:

```
{<constraint to check>, <number of parameters to the function>, <interface0>, ..., interfaceN}}
```
note: parameter0 ... parameterN are integers representing an interface. 0 means p0, 1 means p1, etc...


# Running PTP tests on amazon EC2 or local VM
## Virtual CLOCK_REALTIME on Kind/netdevsim

Kind workers share the host `CLOCK_REALTIME`. For DKMS CI, each worker gets a
stand-in mock PHC (`scripts/create-vrt-clocks.sh`) and the linuxptp image wraps
`phc2sys` with an LD_PRELOAD shim (`scripts/ptp-vrt/`) so `-a -r` steers that
PHC while logs still say `CLOCK_REALTIME`.

- Created at cluster install when `DKMS_MODE=true` and `PTP_VRT_ENABLE=true` (default).
- `PTP_VRT_ENABLE=false` takes precedence over `DKMS_MODE=true` and keeps
  `DisableAllSlaveRTUpdate: true`, so local DKMS runs with VRT disabled do not
  expect slave RT updates.
- `run-tests.sh` sets `DisableAllSlaveRTUpdate: false` when `DKMS_MODE=true` or when
  VRT device files are already present (so re-runs need not pass `DKMS_MODE`),
  unless `PTP_VRT_ENABLE=false`.
- Host `date` / real RT are not moved. See `scripts/ptp-vrt/README.md`.

## Using netdevsim framework to simulate PHC
Existing netdevsim framework defines simulated clocks (not truly functional), supports virtual interfaces capable of transmitting frames. See: [link](https://developers.redhat.com/blog/2018/10/22/introduction-to-linux-interfaces-for-virtual-networking?source=sso#netdevsim)
Maciek Machnikowski(Nvidia)/Milena Olech (intel) video describes a simple netdevsim kernel patch to add real simulated clocks (phc_mock) to simulate ptp: [link]( https://www.youtube.com/watch?v=txgekOBen6c)
We are extending the initial idea to be able to test ptp-operator scenarios which would otherwise require real hardware:
- added support for pci ID reporting: enable defining NICs with multiple ports
- added support for one PHC per NIC instead of 1 PHC per port
- integration into test network
Future work for netdevsim:
- make netdevsim interfaces appear in lspci
- handle better clock reset

We created a VM with the modifications specified above and optimized to run in AWS.

## Integrating netdevsim into a simulated network
Netdevsim defines interface pairs connected by a virtual link. The servers (kind worker containers) are connected **directly** to each other, without any switch in between: each netdevsim link is a point-to-point connection carrying the PTP frames between exactly 2 ports. Every clock pair that needs to communicate (GM to slave, BC master port to downstream slave, ...) must therefore share a direct link, and a grand master feeding 2 remote ports (dual follower clock, dual NIC BC) needs 2 ports.

The CI topology created by `configServers.sh` is shown below: three workers, 7 netdevsim NICs (14 ports), the 7 direct links (L1–L7), and each NIC's shared PHC clock id. The WPC NICs (worker nic1 and worker2 nic1) also show their shared E810 clock identity; `wpc=1` is set on one port of each (the DPLL lives there, GNSS only on the GM):

![ptp-ci-direct](doc/ptp-ci-direct.svg)

## Using a Kind cluster and netdevsim to created ptp-operator configurations
The overall configuration for of the ptp CI test cluster is described above: a kind cluster with 3 workers ("servers") whose netdevsim ports are directly connected. The L2 discovery and graph solver resolve the OC, BC, DualNICBC, DualNICBCHA, DualFollower, TGM, TGMOC, TGMBC and TBC scenarios from this cabling — the scenario sections above show, for each mode, where the clocks and clock ports land (scenario-*.svg). TGM/TGMOC/TGMBC and TBC use netdevsim `wpc=1` plus `gnss-sim` for GNSS/DPLL (see [Netdevsim PTP simulation internals](#netdevsim-ptp-simulation-internals)). TBC uses the same single topology as the T-GM modes: the WPC T-GM runs on `worker2` (`ens3f0`/`ens3f1`) and the clock under test is the 3-port WPC NIC on `worker` (`ens1f0` receiver, `ens1f1` DPLL, `ens1f2` transmitter); no software GM is used. See the TBC section and `doc/ptp-test-diagrams.drawio` page `scenario-tbc`. The multi-page draw.io source for the README diagrams is [doc/ptp-test-diagrams.drawio](doc/ptp-test-diagrams.drawio) (one page per SVG; export a page to SVG with the same name under `doc/`).

## Scripts documentation
- `configpair.sh`: creates a 2 netdevsim interfaces and connected via a virtual link
```
  ./configpair.sh <port1 netdevsim ID> <port2 netdevsim ID> <iface on side 1> <iface on side 2> \
    <port1 logical clock/PHC id> <port2 logical clock/PHC id> \
    <port1 container> <port2 container> <port1 PCI id> <port2 PCI id> \
    [wpc] [hw_clock_id1] [hw_clock_id2]
```
`wpc=1` enables the DPLL/GNSS emulation on side 1; `hw_clock_idN` is the
NIC's E810 EUI-64 identity (written to the fake PCI DSN and used as the
DPLL `clock_id`) and defaults to the EUI-64 of that port's MAC. Ports of
one NIC must be created with the same `hw_clock_id`.
- `configServers.sh`: creates the netdevsim NICs and direct server-to-server links of the CI topology
- `deploy-prometheus.sh`: Deploys prometheus
- `kind-config.yaml`: reference kind cluster configuration
- `reset-devices.sh`: loads the netdevsim kernel driver
- `run-on-vm.sh`: top level script called by the github action to run CI tests.  Can also be used on local VM with netdevsim to run tests locally.
- `run-tests.sh`: Configurable PTP conformance test runner. Supports serial, parallel, or both execution kinds, selectable test modes, and optional linuxptp-daemon image for pmc pod tests. For `tgm`/`tgmoc`/`tgmbc`/`tbc`, gnss-sim is deployed when a Kind netdevsim cluster is detected (`GNSS_SIM_DEPLOY=auto`, default). Use `GNSS_SIM_DEPLOY=on` to force deploy, or `off` to use baremetal GNSS.
```
./run-tests.sh --kind <serial|parallel|both> --mode <modes> [--loglevel <level>] [--linuxptp-daemon-image <url>]
```
- `create-vrt-clocks.sh`: per-node stand-in mock PHCs for virtual CLOCK_REALTIME (DKMS CI)
- `ptp-vrt/`: phc2sys LD_PRELOAD shim + wrapper (baked into linuxptp-daemon image)
- `fix-certs.sh`: Fix certificates for the linuxptp-daemon in Kind
- `install-tools.sh`: install tools such as ginkgo, go, ...
- `prepare-kind.sh`: basic configuration to make the kind clusted look like a openshift cluster
- `retry.sh`: retry command
```
./retry.sh <timeout> <interval> <command>
```
- `create-local-registry.sh`: creare local docker registry
- `k8s-start.sh`: starts the kind cluster

## ptp-tools
The ptp-tools list a set set a make targets to build all images required to run the ptp-operator

To build all images (ptp-operator, linuxptp-daemon, kube-rbac-proxy, cloud-event-proxy) in a single personal repository. First create a repository in quay.io or another registry the same repository will be used to store all various debug images. The tag part of the image url indicates the image type.


The command uses a single quay.io repository ans stores the different images as tags:
- `cep` tag: cloud-event-proxy
- `ptpop` tag: ptp-operator
- `lptpd` tag: linuxptp-daemon
- `krp` tag: kube-rbac-proxy


```
IMG_PREFIX=quay.io/<user>/<repo> make podman-buildall
```

To push all images:
```
IMG_PREFIX=quay.io/<user>/<repo> make podman-pushall
```

To deploy all containers including cloud-event-proxy sidecar:
```
IMG_PREFIX=quay.io/<user>/<repo> make deployall
```

## Netdevsim PTP simulation internals

Hardware-free PTP Telecom Grandmaster (T-GM) simulation and testing
infrastructure. Enables end-to-end CI tests — including GNSS signal
loss/recovery, clock class transitions, and cascading holdover — without
physical GNSS receivers or Intel E810 NICs.

### Glossary

| Acronym | Definition |
|---------|------------|
| ACK | Acknowledgment (UBX response frame) |
| API | Application Programming Interface |
| BC | Boundary Clock (PTP node that acts as both master and slave) |
| CC | Clock Class (ITU-T quality level, e.g., CC6 = locked) |
| CFG | Configuration (UBX message class 0x06) |
| CI | Continuous Integration |
| DGPS | Differential GPS (enhanced accuracy GPS) |
| DPLL | Digital Phase-Locked Loop (hardware clock synchronization component) |
| DR | Dead Reckoning (position estimation without satellite fix) |
| EEC | Ethernet Equipment Clock (ITU-T G.8262 synchronization standard) |
| EXTTS | External Timestamp (PTP hardware clock input event) |
| FIFO | First In, First Out (kernel buffer queue) |
| GGA | GPS Fix Data (NMEA 0183 sentence type for position and fix quality) |
| GM | Grandmaster (PTP clock hierarchy root) |
| GNSS | Global Navigation Satellite System (GPS, GLONASS, Galileo, BeiDou) |
| GNGGA | Multi-constellation GGA sentence (GN = multi-GNSS talker ID) |
| GNRMC | Multi-constellation RMC sentence (Recommended Minimum data) |
| GPZDA | GPS Time and Date sentence |
| HTTP | Hypertext Transfer Protocol |
| IRQ | Interrupt Request |
| iTOW | GPS Time of Week in milliseconds (UBX NAV-CLOCK field) |
| MON | Monitor (UBX message class 0x0A) |
| NAV | Navigation (UBX message class 0x01) |
| NIC | Network Interface Card |
| NMEA | National Marine Electronics Association (text protocol for GPS data) |
| OC | Ordinary Clock (PTP endpoint, either master-only or slave-only) |
| OVS | Open vSwitch (software network switch) |
| PCI | Peripheral Component Interconnect (hardware bus standard) |
| PPS | Pulse Per Second (1 Hz timing signal from GNSS) |
| PTP | Precision Time Protocol (IEEE 1588) |
| PTY | Pseudo-Terminal (virtual serial port pair) |
| SyncE | Synchronous Ethernet (ITU-T G.8261, frequency sync over Ethernet) |
| tAcc | Time Accuracy estimate in nanoseconds (UBX NAV-CLOCK field) |
| TAI | International Atomic Time (monotonic timescale, no leap seconds) |
| T-GM | Telecom Grandmaster (ITU-T G.8275.1 PTP profile, GNSS-locked) |
| TGM | Telecom Grandmaster test mode (T-GM only) |
| TGMBC | Telecom Grandmaster + Boundary Clock test mode |
| TGMOC | Telecom Grandmaster + Ordinary Clock test mode |
| UBX | u-blox proprietary binary protocol (for GNSS receiver control) |
| VLAN | Virtual Local Area Network (IEEE 802.1Q) |
| WPC | Westport Channel (Intel E810 ICE NIC series with DPLL/GNSS support) |

---

### 1. Architecture

#### 1.1 Kernel Simulation Layer

The netdevsim module creates the hardware-equivalent devices per netdevsim
device when it is registered with `wpc=1`. Any number of WPC NICs can be
created; each gets its own PPS/EEC DPLLs, pins, `/dev/gnssN` and timers,
keyed by the NIC's E810 clock identity (`hw_clock_id`, exposed as the fake
PCI DSN and used as the DPLL `clock_id`):

```mermaid
flowchart LR
    nsim_bus["netdevsim bus<br/>wpc=1 flag"]

    subgraph dpll_devices [DPLL Devices]
        dpll_pps["PPS DPLL<br/>LOCKED_HO_ACQ"]
        dpll_eec["EEC DPLL<br/>LOCKED_HO_ACQ"]
    end

    subgraph dpll_pins [DPLL Pins]
        gnss_pin["GNSS-1PPS<br/>input, 1 Hz"]
        synce_pins["SyncE pins<br/>output, 10 MHz"]
    end

    subgraph char_devices [Character Devices]
        gnss_dev["/dev/gnssN<br/>GNSS char device"]
        ptp_mock["ptp_mock<br/>PTP clock + EXTTS"]
    end

    subgraph timers [Periodic Timers]
        ubx_timer["UBX 1 Hz<br/>NAV-STATUS + NAV-CLOCK"]
        ntf_timer["DPLL 1 Hz<br/>change notifications"]
    end

    nsim_bus --> dpll_devices & dpll_pins & char_devices & timers
```

#### 1.2 Data Flow: NMEA and Clock Synchronization

gnss-sim (built from source, runs on the host) generates NMEA sentences
and writes them into `/dev/gnssN`. The kernel echoes them to readers and
parses GGA fix quality to drive UBX responses:

```mermaid
flowchart LR
    gnss_sim["gnss-sim<br/>NMEA generator<br/>+ HTTP API"]

    subgraph kernel [Kernel]
        gnss_dev["/dev/gnssN"]
        gga_parser["GGA parser"]
        ubx_timer["UBX timer<br/>NAV-STATUS"]
        ptp_mock["ptp_mock<br/>EXTTS 1PPS"]
        ntf_timer["DPLL ntf timer"]
    end

    subgraph daemon [linuxptp-daemon pod]
        ts2phc["ts2phc"]
        gpsd["gpsd"]
        ubxtool["ubxtool"]
        monitor["MonitorGNSSEvents<br/>WithUblox"]
        ptp4l["ptp4l"]
        phc2sys["phc2sys<br/>(ptp-vrt mock PHC on Kind)"]
    end

    gnss_sim -->|"write NMEA"| gnss_dev
    gnss_dev -->|"read FIFO"| ts2phc
    gnss_dev -->|"read FIFO"| gpsd
    gnss_dev --> gga_parser -->|"gnss_gps_fix"| ubx_timer
    ubx_timer -->|"NAV-STATUS"| gnss_dev
    ptp_mock -->|"EXTTS 1PPS"| ts2phc
    ts2phc --> ptp4l
    ptp4l -->|"CLOCK_REALTIME (ptp-vrt)"| phc2sys
    gpsd --> ubxtool --> monitor
    ntf_timer -->|"dpll_pin_change_ntf"| daemon
```

#### 1.3 Event Pipeline and Test Orchestration

GNSS state changes propagate through cloud events to a test consumer.
The Ginkgo test suite drives signal loss/recovery via the gnss-sim HTTP
API and observes results through metrics and the event consumer:

```mermaid
flowchart LR
    subgraph tests [Ginkgo test suite]
        tgm["TGM:<br/>signal loss/recovery"]
        tgmoc["TGMOC:<br/>GM + OC sync"]
        tgmbc["TGMBC:<br/>GM + BC holdover"]
    end

    gnss_sim["gnss-sim<br/>HTTP API"]

    subgraph daemon [linuxptp-daemon pod]
        monitor["MonitorGNSSEvents"]
        event_handler["EventHandler"]
        metrics["metrics endpoint"]
    end

    cloud_proxy["cloud-event-proxy"]
    consumer["event consumer"]

    tests -->|"POST /signal/loss<br/>POST /signal/restore"| gnss_sim
    tests -->|"curl metrics<br/>kubectl exec"| daemon
    tests -->|"subscribe"| consumer
    monitor --> event_handler --> cloud_proxy --> consumer
```

---

### 2. Kernel: netdevsim DPLL/GNSS/UBX

**File:** `drivers/net/netdevsim/dpll.c`

#### 2.1 DPLL Emulation

A pair of DPLL devices is registered when a netdevsim device is created
with `wpc=1`:

```
echo "1 0001:1f:01.0 1 1 1 1 4823557480841474" > /sys/bus/netdevsim/new_device
                                        ^ ^-- hw_clock_id (EUI-64 0x001122fffe330102)
                                        |
                                        +---- wpc flag
```

`hw_clock_id` is optional and falls back to the logical clock id when
omitted. It is the NIC identity: the fake PCI config space carries it as
the DSN serial (4 KiB extended config space) and the DPLL uses it as the
netlink `clock_id`, so linuxptp-daemon can resolve `clockId[<iface>]`
from that port and associate the leading interface with the right DPLL.
All ports of one NIC are created with the same value; different WPC NICs
use different values, which is what allows a T-GM and a T-BC clock under test to be
active simultaneously.

```mermaid
flowchart LR
    subgraph dpll_pair [DPLL Device Pair]
        pps["PPS DPLL<br/>LOCKED_HO_ACQ<br/>mode: automatic"]
        eec["EEC DPLL<br/>LOCKED_HO_ACQ<br/>mode: automatic"]
    end

    subgraph pins [DPLL Pins]
        gnss["GNSS-1PPS<br/>type: gnss<br/>direction: input<br/>freq: 1 Hz<br/>phase-offset: 0"]
        synce1["ens1f0<br/>type: synce-eth-port<br/>direction: output<br/>freq: 10 MHz"]
        synce2["ens1f1<br/>type: synce-eth-port<br/>direction: output<br/>freq: 10 MHz"]
    end

    gnss -->|connected| pps
    synce1 -->|connected| pps
    synce2 -->|connected| pps
    pps -.->|"dpll_netdev_pin_set"| synce1 & synce2
```

**Pin operations:**

| Op | GNSS pin | SyncE pins |
|----|----------|------------|
| `frequency_get` | 1 Hz | 10 MHz |
| `direction_get` | input | output |
| `state_on_dpll_get` | connected | connected |
| `phase_offset_get` | 0 | 0 |

#### 2.2 Virtual GNSS Device and UBX Protocol

A `gnss_device` is registered on the same PCI parent as the netdevsim NIC,
creating `/dev/gnssN`. The `write_raw` callback processes two protocols:

```mermaid
flowchart TD
    write["/dev/gnssN write"]
    write -->|"buf starts with '$'"| nmea_branch["NMEA sentence"]
    write -->|"buf starts with 0xB5 0x62"| ubx_branch["UBX frame"]
    write -->|"other"| discard["silently discard"]

    nmea_branch --> gga_check{"contains GGA?"}
    gga_check -->|yes| parse_fix["parse fix quality<br/>update gnss_gps_fix"]
    gga_check -->|no| echo_only["echo only"]
    parse_fix --> read_fifo["gnss_insert_raw"]
    echo_only --> read_fifo

    ubx_branch --> ubx_class{"class?"}
    ubx_class -->|"MON (0x0A)"| mon_poll{"MON-VER or MON-HW?"}
    ubx_class -->|"CFG (0x06)"| cfg_req["CFG-MSG / CFG-VALSET /<br/>CFG-CFG (SAVE) / CFG-PRT"]
    ubx_class -->|"ACK (0x05) or other"| discard_ack["ignore"]

    mon_poll -->|yes| mon_resp["MON-VER (PROTVER=29.20)<br/>or MON-HW (healthy antenna)"]
    cfg_req -->|"CFG-MSG enables NAV messages"| enable_timer["enable 1 Hz ubx_timer<br/>+ ACK-ACK"]
    cfg_req -->|"other CFG"| ack_cfg["ACK-ACK"]

    mon_resp --> read_fifo
    enable_timer --> read_fifo
    ack_cfg --> read_fifo
```

**UBX periodic timer (`ubx_timer`):**

Once enabled by a CFG-MSG write, a 1 Hz `hrtimer` fires and injects:

1. **NAV-STATUS** (class=0x01, id=0x03, 16-byte payload) — contains `gpsFix`,
   flags, time-to-first-fix
2. **NAV-CLOCK** (class=0x01, id=0x22, 20-byte payload) — contains iTOW,
   clock bias, drift, tAcc, fAcc

Both are inserted via `gnss_insert_raw()` under `gnss_lock` spinlock and
share one iTOW sampled per tick. linuxptp-daemon pairs NAV-STATUS with
NAV-CLOCK only when their iTOW matches, so sampling the clock once avoids
dropping a pair at a millisecond boundary.

#### 2.3 Dynamic gpsFix from NMEA GGA

The GGA parser (`nsim_parse_gga_fix`) scans the write buffer for any
`$??GGA` sentence and extracts fix quality from field 6. The buffer may
contain multiple concatenated NMEA sentences (e.g., GNRMC + GNGGA + GPZDA
in a single write), so the parser searches for `$` markers rather than
only checking the first byte.

**GGA-to-gpsFix mapping:**

| GGA Quality (field 6) | Meaning | UBX gpsFix | NAV-STATUS flags |
|------------------------|---------|------------|------------------|
| 0 | Invalid / no fix | 0x00 (NoFix) | 0x00 |
| 1 | GPS fix | 0x03 (3D) | 0x0D (gpsFixOk + wknSet + towSet) |
| 2 | DGPS fix | 0x03 (3D) | 0x0D |
| 6 | Estimated (DR) | 0x01 (Dead Reckoning) | 0x00 |
| other | — | 0x03 (3D) | 0x0D |

NAV-CLOCK `tAcc` reflects both GNSS fix state and DPLL lock status:

| Condition | `tAcc` (ns) |
|-----------|-------------|
| `gpsFix >= 2` (valid fix) | 10 |
| `gpsFix < 2`, DPLL in HOLDOVER | 10 |
| `gpsFix < 2`, DPLL in UNLOCKED (freerun) | 999,999 |

During HOLDOVER the oscillator is still in-spec, so `tAcc` stays low.
This prevents the daemon's `isOffsetInRange()` check from bypassing the
HOLDOVER state. Once the DPLL holdover timeout expires and transitions to
UNLOCKED, `tAcc` spikes to 999,999 ns, matching real hardware behavior
where the oscillator eventually drifts out of spec.

#### 2.4 DPLL Notification Timer

A separate 1 Hz `hrtimer` defers `dpll_device_change_ntf` and
`dpll_pin_change_ntf` calls to a workqueue (`ntf_work`). This is necessary
because:

- The DPLL notification functions acquire a mutex (cannot be called from
  hard-IRQ context)
- Late-joining userspace consumers (linuxptp-daemon starting after device
  creation) need to receive initial pin state including phase offset

Notifications use `genlmsg_multicast_allns` to deliver to all network
namespaces, so daemons in Kind cluster worker containers receive them.
Every pin/DPLL set operation (state, priority, direction, phase adjust,
frequency) also schedules the same work, so the daemon re-reads state
immediately after a profile apply instead of waiting for the next tick.

#### 2.5 PTP Mock EXTTS

**File:** `drivers/ptp/ptp_mock.c`

The mock PTP clock provides external timestamp (EXTTS) capability for
ts2phc, which requires a hardware 1PPS input pin.

| Feature | Value |
|---------|-------|
| Pins | 2 (pin 0: "NONE", pin 1: "GNSS1PPS") |
| EXTTS channels | 1 |
| Initial time | `ktime_get_real_ns()` (wall clock) |
| EXTTS timer | 1 Hz hrtimer, TAI-aligned timestamps |

The EXTTS timer generates `PTP_CLOCK_EXTTS` events with timestamps aligned to
the TAI second boundary (`ktime_get_clocktai_ns()` rounded down). This gives
ts2phc an offset of approximately 0 ns.

#### 2.6 Device Creation Flow

```mermaid
sequenceDiagram
    participant User as sysfs write
    participant Bus as nsim_bus
    participant Dev as nsim_dev
    participant DPLL as nsim_dpll
    participant GNSS as gnss_device
    participant PTP as ptp_mock

    User->>Bus: echo "id pci clk ports queues wpc hw_clock_id" > new_device
    Bus->>Bus: store wpc flag
    Bus->>Dev: nsim_drv_probe()
    Dev->>Dev: create netdevs

    alt wpc == 1
        Dev->>DPLL: nsim_dpll_init()
        DPLL->>DPLL: register PPS + EEC DPLL devices (clock_id = hw_clock_id)
        DPLL->>DPLL: register GNSS pin + SyncE pins
        DPLL->>GNSS: gnss_allocate_device() + gnss_register_device()
        Note over GNSS: /dev/gnssN created (one per WPC NIC)
        DPLL->>DPLL: start ntf_timer (1 Hz)
        DPLL->>DPLL: init ubx_timer (started on CFG-MSG)
    end

    Dev->>PTP: mock_phc_create()
    Note over PTP: /dev/ptpN created with EXTTS support
```

#### 2.7 Signal Loss/Recovery Data Flow

```mermaid
sequenceDiagram
    participant Test as CI Test
    participant Sim as gnss-sim
    participant Kernel as netdevsim /dev/gnss0
    participant Timer as UBX 1Hz timer
    participant UBX as ubxtool
    participant Daemon as linuxptp-daemon
    participant Events as cloud-event-proxy

    Note over Kernel: gnss_gps_fix = 3 (initial)
    Timer->>Kernel: NAV-STATUS gpsFix=3
    Kernel->>UBX: read gpsFix=3
    UBX->>Daemon: GNSS LOCKED

    Test->>Sim: POST /signal/loss
    Sim->>Kernel: $GNGGA,...,0,...  (fix quality = 0)
    Kernel->>Kernel: parse GGA -> gnss_gps_fix = 0
    Kernel->>Kernel: DPLL: LOCKED → HOLDOVER
    Timer->>Kernel: NAV-STATUS gpsFix=0, flags=0x00
    Timer->>Kernel: NAV-CLOCK tAcc=10 (holdover, still in-spec)
    Kernel->>UBX: read gpsFix=0
    UBX->>Daemon: GNSS HOLDOVER (CC7)
    Daemon->>Events: ptp-state-change (HOLDOVER)
    Note over Kernel: After holdover timeout (30s default)
    Kernel->>Kernel: DPLL: HOLDOVER → UNLOCKED
    Timer->>Kernel: NAV-CLOCK tAcc=999999 (out of spec)
    UBX->>Daemon: GNSS FREERUN (CC248)
    Daemon->>Events: ptp-state-change (FREERUN)

    Test->>Sim: POST /signal/restore
    Sim->>Kernel: $GNGGA,...,1,...  (fix quality = 1)
    Kernel->>Kernel: parse GGA -> gnss_gps_fix = 3
    Timer->>Kernel: NAV-STATUS gpsFix=3, flags=0x0D
    Timer->>Kernel: NAV-CLOCK tAcc=10
    Kernel->>UBX: read gpsFix=3
    UBX->>Daemon: GNSS LOCKED
    Daemon->>Events: gnss-state-change (SYNCHRONIZED)
    Events->>Test: event received, assertion passes
```

---

### 3. gnss-sim

**Source:** `ptp-tools/gnss-sim/`

A userspace Go tool that simulates a GNSS receiver, generating NMEA
sentences at 1 Hz and providing an HTTP API for test control.

#### 3.1 Output Backends

```mermaid
flowchart TB
    subgraph gnss_sim [gnss-sim process]
        generator["NMEA Generator<br/>1 Hz: GNRMC, GNGGA, GPZDA"]
        api["HTTP API<br/>:9200"]
        dpll_sim["DPLL State Machine<br/>LOCKED / HOLDOVER / FREERUN"]
    end

    subgraph outputs [Output Backends]
        kernel_dev["/dev/gnss0<br/>--gnss-dev<br/>kernel GNSS char device"]
        pty1["/var/run/ptp/ttyGNSS_GNSS0<br/>--pty-links<br/>PTY pair (self-managed)"]
        file["stdout or file<br/>--outputs<br/>plain file I/O"]
    end

    generator --> kernel_dev
    generator --> pty1
    generator --> file
    api -->|"signal loss/restore"| generator
    api -->|"state queries"| dpll_sim
```

Each NMEA sentence is written individually (one `Write()` call per sentence)
to ensure the kernel's GGA parser sees each sentence at the start of a buffer.

**PTY self-management (`pty.go`):** Creates PTY pairs directly using kernel
ioctls (`TIOCGPTN`, `TIOCSPTLCK`) on `/dev/ptmx`, with symlinks like
`/var/run/ptp/ttyGNSS_GNSS0 -> /dev/pts/N`. Writes use `syscall.Write` with
`O_NONBLOCK` — `EAGAIN` and `EIO` are silently dropped so the simulator
loop never stalls when no reader is attached.

**Kernel GNSS device (`--gnss-dev`):** Opens the kernel GNSS character
device and writes NMEA sentences directly. The kernel's `gnss_insert_raw()`
relays them into the device's read FIFO, so ts2phc and gpsd reading the
same `/dev/gnss0` receive the stream natively. `openGNSSDev()` polls for
device appearance with a 30-second timeout to handle the race between
kernel module loading and gnss-sim startup.

#### 3.2 Deployment

```mermaid
flowchart TD
    start["configGNSS.sh"]
    start --> require["require GNSS_SIM_IMAGE"]
    require --> cleanup["delete prior gnss-sim Deployment/pod"]
    cleanup --> apply["kubectl apply gnss-sim-deployment.yaml<br/>hostNetwork + /dev + /sys + /var/run/ptp"]
    apply --> ready["wait Deployment available"]
    ready --> detect{"pod: /dev/gnss* exists?"}

    detect -->|yes| hybrid["Hybrid mode in pod:<br/>--gnss-dev /dev/gnss0"]
    detect -->|no| pty_only["PTY-only mode in pod:<br/>--pty-links /var/run/ptp/ttyGNSS_*"]

    hybrid --> health["curl nodeIP:API_PORT/health"]
    pty_only --> health
```

`scripts/configGNSS.sh` requires `GNSS_SIM_IMAGE` and applies
`scripts/gnss-sim-deployment.yaml` as a Kubernetes Deployment in
`openshift-ptp` (hostNetwork, privileged, host `/dev`, `/sys`, and
`/var/run/ptp` mounts). The container auto-selects kernel GNSS or the
PTY fallback; PTYs are created inside the pod on the hostPath
`/var/run/ptp` so linuxptp-daemon pods that mount the same path can
read them.

---

### 4. Network Topology

`configServers.sh` builds one topology shared by all scenarios: 3 kind
workers, 7 netdevsim NICs (14 ports) and 7 point-to-point links (no
switch). Ports of one NIC share a PHC (the `clk` id); the WPC NICs also
share one E810 clock identity (`hw_clock_id` → DSN → DPLL `clock_id`).
Only the port marked `wpc=1` carries the DPLL/GNSS instance.

| NIC | Node | Ports | PHC (clk) | WPC |
|-----|------|-------|-----------|-----|
| nic1 | worker | ens1f0 / ens1f1 / ens1f2 | 1 | **yes** — DPLL on `wpc=1` ens1f1, identity `001122.fffe.330102` |
| nic2 | worker | ens2f0 / ens2f1 | 2 | no |
| nic1 | worker2 | ens3f0 / ens3f1 | 3 | **yes** — DPLL+GNSS on `wpc=1` ens3f0, identity `001122.fffe.330201` |
| nic2 | worker2 | ens4f0 / ens4f1 | 4 | no |
| nic1 | worker3 | ens5f0 | 5 | no |
| nic2 | worker3 | ens6f0 | 6 | no |
| nic3 | worker3 | ens7f0 / ens7f1 / ens7f2 | 7 | no |


```mermaid
flowchart TB
    subgraph w1 ["kind-netdevsim-worker (server 1)"]
        w1n1["nic1 · clk 1 · WPC<br/>ens1f0 / ens1f1 / ens1f2<br/>id 001122.fffe.330102"]
        w1n2["nic2 · clk 2<br/>ens2f0 / ens2f1"]
    end
    subgraph w2 ["kind-netdevsim-worker2 (server 2)"]
        w2n1["nic1 · clk 3 · WPC<br/>ens3f0 / ens3f1<br/>id 001122.fffe.330201"]
        w2n2["nic2 · clk 4<br/>ens4f0 / ens4f1"]
    end
    subgraph w3 ["kind-netdevsim-worker3 (server 3)"]
        w3n1["nic1 · clk 5<br/>ens5f0"]
        w3n2["nic2 · clk 6<br/>ens6f0"]
        w3n3["nic3 · clk 7<br/>ens7f0 / ens7f1 / ens7f2"]
    end

    w1n1 ---|"L1 ens1f0 ↔ ens3f0"| w2n1
    w1n2 ---|"L2 ens2f0 ↔ ens3f1"| w2n1
    w1n1 ---|"L3 ens1f1 ↔ ens5f0"| w3n1
    w1n2 ---|"L4 ens2f1 ↔ ens6f0"| w3n2
    w2n2 ---|"L5 ens4f0 ↔ ens7f0"| w3n3
    w2n2 ---|"L6 ens4f1 ↔ ens7f1"| w3n3
    w1n1 ---|"L7 ens1f2 ↔ ens7f2"| w3n3
```

| Link | Endpoints | Role |
|------|-----------|------|
| L1 | `worker.ens1f0` ↔ `worker2.ens3f0` | WPC T-GM anchor ↔ clock-under-test receiver / BC slave / OC |
| L2 | `worker.ens2f0` ↔ `worker2.ens3f1` | WPC T-GM sibling ↔ worker nic2 |
| L3 | `worker.ens1f1` ↔ `worker3.ens5f0` | clock-under-test DPLL / transmitter 1 |
| L4 | `worker.ens2f1` ↔ `worker3.ens6f0` | worker nic2 ↔ worker3 nic2 |
| L5 | `worker2.ens4f0` ↔ `worker3.ens7f0` | follower port 0 |
| L6 | `worker2.ens4f1` ↔ `worker3.ens7f1` | follower port 1 |
| L7 | `worker.ens1f2` ↔ `worker3.ens7f2` | T-BC transmitter 2 |

The PTP daemon DaemonSet mounts host `/dev` into the linuxptp container so
it can access `/dev/gnssN`. The E810 plugin bundle is always applied because
the kernel virtual GNSS device responds to the UBX protocol, so
gpsd/ubxtool initialization succeeds without real hardware. The WPC T-GM
lives on `worker2`; the T-BC clock under test and the T-GM modes use the same cabling.

### 5. Test Modes

| Mode | Topology |
|------|----------|
| `tgm` | WPC T-GM only (signal loss/recovery, clock class transitions, cloud events) |
| `tgmoc` | WPC T-GM + downstream OC (same LAN) |
| `tgmbc` | WPC T-GM + BC slave + BC master + optional downstream OC (cascading holdover) |
| `tbc` | WPC T-BC clock under test (3-port `worker` nic1) locked to a TGM (`test-wpc-grandmaster`, WPC T-GM) on `worker2` nic1 (`ens3f0` + `ens3f1`, GNSS via gnss-sim) |

The `tbc` mode uses the current WPC T-GM path (no software GM): the clock under test
is the 3-port WPC NIC on `worker` and the T-GM is on `worker2`. Each WPC
NIC has its own DPLL/GNSS keyed by its E810 identity, so both are active
at once. The existing T-BC serial specs run unchanged and verify the
announced `grandmasterIdentity`, source qualification and the holdover/
outage checks. They accept lab transients (248 instead of 135, or 135
persisting after the timeout), so a pass does not require the full
6 → 135 → 165 → 248 → 6 sequence. The DPLL phase loop itself is
idealized (reported phase offset stays 0), so physical pull-in/drift are
not modeled; see [T-BC emulation boundary](#t-bc-emulation-boundary-netdevsim).

```mermaid
flowchart LR
    subgraph tgmoc_topo ["TGMOC Topology"]
        gm1["WPC T-GM<br/>ens3f0 + GNSS (worker2)"]
        oc1["OC Slave<br/>ens1f0 (worker)"]
        gm1 -->|"L1 direct link"| oc1
    end
```

```mermaid
flowchart LR
    subgraph tgmbc_topo ["TGMBC Topology"]
        gm2["WPC T-GM<br/>ens3f0 + GNSS (worker2)"]
        bc_slave["BC Slave<br/>ens1f0 (worker)"]
        bc_master["BC Master<br/>ens1f1 (worker)"]
        oc2["OC Slave<br/>ens5f0 (worker3)"]
        gm2 -->|"L1"| bc_slave
        bc_slave ---|"same WPC NIC"| bc_master
        bc_master -->|"L3"| oc2
    end
```

**Test coverage:**

| Context | Test | What it verifies |
|---------|------|-----------------|
| TGM | Signal loss/recovery events | GNSS state change, clock class 6 -> 7 -> 248 -> 6, cloud events |
| TGM | Process status | ts2phc, ptp4l, phc2sys running; CLOCK_REALTIME LOCKED (gpsd omitted: gnss-sim owns /dev/gnssN) |
| TGM | Clock state via metrics | `openshift_ptp_clock_class` reaches 6 |
| TGM | DPLL state via gnss-sim API | DPLL reports LOCKED |
| TGMOC | GM process status + CC6 | ts2phc, ptp4l running; clock class reaches 6 |
| TGMOC | Downstream OC sync | OC slave synchronized to WPC T-GM |
| TGMBC | GM + BC reach Locked CC6 | Both GM and BC achieve clock class 6 |
| TGMBC | Cascading holdover on GNSS loss | Signal loss degrades GM CC, BC cascades; restore recovers both |
| TBC | GM announcements / identity | Announced `grandmasterIdentity` matches the clock-under-test leading-port EUI-64 (`001122.fffe.330102`) |
| TBC | Holdover transitions | Observes 6 → 135 holdover, 165/248 or accepted transients after timeout, and re-lock 6; a pass does not require every transition |
| TBC | Upstream outage/recovery | Source lost/qualified events and clock class measured through PMC |

---

### 6. Kernel Selftests

#### dpll.sh

| # | Test | Validates |
|---|------|-----------|
| 1 | module load | netdevsim loads cleanly |
| 2 | no DPLL before create | clean slate |
| 3 | device creation | `wpc=1` triggers DPLL init |
| 4 | DPLL enumeration | PPS + EEC devices exist |
| 5 | lock status | all `locked-ho-acq` |
| 6 | mode | all `automatic` |
| 7 | module-name | `netdevsim` |
| 8 | pin enumeration | GNSS + SyncE pins |
| 9 | GNSS pin props | `GNSS-1PPS`, input, connected |
| 10 | phase offset | 0 |
| 11 | frequency | 1 Hz |
| 12 | SyncE pin props | output, connected, 10 MHz |
| 13 | SyncE pin count | matches port count |
| 14 | GNSS char device | `/dev/gnssN` exists |
| 15 | GNSS sysfs discovery | netdev -> gnss path |
| 16 | NMEA loopback | write NMEA, read it back |
| 17 | UBX MON-VER | `PROTVER=29.20` response |
| 18 | binary discard | non-NMEA/non-UBX dropped |
| 19 | NMEA+UBX interleave | both protocols coexist |
| 20 | periodic NAV | CFG-MSG enables NAV-STATUS + NAV-CLOCK |
| 21 | default gpsFix | gpsFix=3, flags=0x0D before any NMEA |
| 22 | GGA fix loss | `$GNGGA,...,0,...` sets gpsFix=0, flags=0x00 |
| 23 | GGA fix restore | `$GNGGA,...,1,...` restores gpsFix=3, flags=0x0D |
| 24 | GGA batch write | batched GNRMC+GNGGA in single write still updates gpsFix |
| 25 | teardown | DPLL + GNSS cleaned up |
| 26 | stress | 3x create/destroy cycles |

Uses Python helpers `extract_gps_fix()` and `extract_nav_flags()` to parse
binary NAV-STATUS frames from capture files.

#### ptp_mock.sh

PTP clock creation, dual-pin configuration, EXTTS event generation,
timestamp accuracy validation.
