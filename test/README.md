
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

**Supported in the netdevsim / Kind simulator** via `gnss-sim` and `wpc=1` netdevsim devices (see [netdevsim PTP simulation](../docs/netdevsim-ptp-simulation.md)). `run-tests.sh` deploys gnss-sim automatically when a Kind netdevsim cluster is detected and `--mode` includes `tgm`/`tgmoc`/`tgmbc` (`GNSS_SIM_DEPLOY=auto`). On baremetal, leave simulation off (default) so real GNSS/WPC hardware is used; set `GNSS_SIM_DEPLOY=on` to force the simulator. Illustrative Kind role placement:

![scenario-tgm](doc/scenario-tgm.svg)

On the ptpcimno lab (verified via NodePtpDevice + `/dev/gnss0`), WPC+GNSS is present on **cnfdf31 NIC4 ens4\*** (GNSS on `ens4f0`) and **cnfdf32 NIC6 ens7\*** (GNSS on `ens7f0`). **cnfdf30 has only E810-XXVDA4 (no WPC/GNSS).** TGM fits the existing L1–L6 direct cabling (no inter-node link required for the CUT); see `ptpcimno-topology-direct.drawio` page **TGM**.

#### TGMOC (T-GM + Ordinary Clock)

TGMOC places a WPC T-GM as the grandmaster and a downstream ordinary clock as the clock under test (`PTP_TEST_MODE=TGMOC`). Solver algo `TGMOC` requires WPC+GNSS on the GM ports (`Grandmaster` + `GrandmasterSibling` on the same NIC) and an OC slave on the same LAN but a different node (so priority-override tests cannot wipe the GM):

![multi_tgmoc](doc/multi_tgmoc.svg)

In Kind/netdevsim this resolves for example as (OC CUT: worker.ens1f0, WPC T-GM: worker2.ens3f0/ens3f1 + GNSS):

![scenario-tgmoc](doc/scenario-tgmoc.svg)

#### TGMBC (T-GM + Boundary Clock)

TGMBC places a WPC T-GM as the grandmaster and a boundary clock as the clock under test (`PTP_TEST_MODE=TGMBC`). Solver algos `TGMBC` / `TGMBCWithSlaves` require WPC+GNSS GM ports, a BC slave on the GM LAN (different node), a BC master on the same NIC as the BC slave, and optionally a downstream OC on the BC master LAN (not on the GNSS GM node):

![multi_tgmbc](doc/multi_tgmbc.svg)

In Kind/netdevsim this resolves for example as (BC CUT: worker nic1, WPC T-GM: worker2.ens3f0/ens3f1 + GNSS, optional OC: worker3.ens5f0). Cascading holdover tests assert GM and BC clock-class / `clock_state` through GNSS loss and recovery:

![scenario-tgmbc](doc/scenario-tgmbc.svg)

#### TBC (Telecom Boundary Clock / T-BC)

The TBC configuration exercises a Westport Channel telecom boundary clock: one receiver and two transmitters on the same WPC NIC, with either a local GM on the receiver’s LAN (`PTP_TEST_MODE=TBC`) or an external GM (`EXTERNAL_GM=true`, solver `TBCExtGM`). Auto-config creates PtpConfig `test-wpc-tbc` (profiles `tbc-tr` / `tbc-tt` plus `ts2phc` and E810 interconnections) and, for the local-GM path, `test-grandmaster` on a different node. Downstream-slave solver variants (`TBCWithSlaves*`) exist but are not selected by the current deploy path.

Local GM constraints (algo `TBC`):

![multi_tbc](doc/multi_tbc.svg)

External GM constraints (algo `TBCExtGM`, `EXTERNAL_GM=true`):

![multi_tbc_extgm](doc/multi_tbc_extgm.svg)

**Not supported in the netdevsim / Kind simulator.** WPC (and GNSS for local GM) requirements are not met in CI. Illustrative role placement:

![scenario-tbc](doc/scenario-tbc.svg)

On ptpcimno, local-GM TBC needs the 3-port WPC on **cnfdf31 NIC4** as CUT and the WPC+GNSS on **cnfdf32 NIC6** as local GM. **L1–L6 do not connect those two WPC NICs** (L3/L4 touch WPC ports but peer non-WPC NICs), so TBC is **not** satisfied by the same direct connections alone — add **L7 `cnfdf31.ens4f1 ↔ cnfdf32.ens7f2`** (spare WPC ports). See `ptpcimno-topology-direct.drawio` page **TBC**.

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
		{{int(StepSameLan2), 2, 0, 2}, {int(StepSameNode), 2, 0, 2, Negative}}, // p2: OC CUT, same LAN, different node
	}

	TGMBCAlgo := [][][]int{
		{{int(StepIsWPCNic), 1, 0}, {int(StepHasGNSSDevice), 1, 0}}, // p0: WPC GM + GNSS
		{{int(StepIsWPCNic), 1, 1}, {int(StepSameNic), 2, 0, 1}},    // p1: WPC sibling
		{{int(StepSameLan2), 2, 0, 2}, {int(StepSameNode), 2, 0, 2, Negative}}, // p2: BC slave (CUT), same LAN, different node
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

The CI topology created by `configServers.sh` is shown below (nodes, NICs with their PHC clock, and the 6 direct links; the L1–L6 roles match the scenario illustrations):

![ptp-ci-direct](doc/ptp-ci-direct.svg)

## Using a Kind cluster and netdevsim to created ptp-operator configurations
The overall configuration for of the ptp CI test cluster is described above: a kind cluster with 3 workers ("servers") whose netdevsim ports are directly connected. The L2 discovery and graph solver resolve the OC, BC, DualNICBC, DualNICBCHA, DualFollower, TGM, TGMOC, and TGMBC scenarios from this cabling — the scenario sections above show, for each mode, where the clocks and clock ports land (scenario-*.svg). TGM/TGMOC/TGMBC use netdevsim `wpc=1` plus `gnss-sim` for GNSS/DPLL (see [netdevsim PTP simulation](../docs/netdevsim-ptp-simulation.md)). TBC still requires Westport Channel hardware (and GNSS for the local-GM path) and is not deployed in the netdevsim simulator; see the TBC section and the lab pages in `ptpcimno-topology-direct.drawio`. The multi-page draw.io source for the README diagrams is [doc/ptp-test-diagrams.drawio](doc/ptp-test-diagrams.drawio) (one page per SVG; export a page to SVG with the same name under `doc/`).

## Scripts documentation
- `configpair.sh`: creates a 2 netdevsim interfaces and connected via a virtual link
```
  ./configpair.sh < port1 netdevsim ID (unique)> <port 2 netdevsim ID (unique)> <name of the interface on side 1 (ptp1)> <name of the interface on side 2 (ptp1)>
# <port1 ptp clock ID A (/dev/ptpA)> < port2 ptp clock ID B (/dev/ptpB)> <port1 container name > <port2 container name> <port1 pci ID> <port2 pci ID>
```
- `configServers.sh`: creates the netdevsim NICs and direct server-to-server links of the CI topology
- `deploy-prometheus.sh`: Deploys prometheus
- `kind-config.yaml`: reference kind cluster configuration
- `reset-devices.sh`: loads the netdevsim kernel driver
- `run-on-vm.sh`: top level script called by the github action to run CI tests.  Can also be used on local VM with netdevsim to run tests locally.
- `run-tests.sh`: Configurable PTP conformance test runner. Supports serial, parallel, or both execution kinds, selectable test modes, and optional linuxptp-daemon image for pmc pod tests. For `tgm`/`tgmoc`/`tgmbc`, gnss-sim is deployed when a Kind netdevsim cluster is detected (`GNSS_SIM_DEPLOY=auto`, default). Use `GNSS_SIM_DEPLOY=on` to force deploy, or `off` to use baremetal GNSS.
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
