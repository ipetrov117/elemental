# Steps

## Customizing the Image

1. Export necessary variables:
   ```bash
   export ELEMENTAL_REPO_ROOT=<cloned_repo_root>
   export CONFIG_DIR=$ELEMENTAL_REPO_ROOT/examples/elemental/customize/single-node-mgmt-cluster
   ```

1. Build local `elemental3` binary:
   ```bash
   make -C $ELEMENTAL_REPO_ROOT build/elemental3
   ```
1. Produce the customized ISO image:
   > **NOTE:** This doc will use ISOs throughout, but all steps should also
   > work with RAW images as well.
   ```bash
   $ELEMENTAL_REPO_ROOT/build/elemental3 customize --type iso --config-dir $CONFIG_DIR --output "$CONFIG_DIR/mgmt-cluster.iso"
   ```

## Booting the Environment

1. Create a disk image:
   ```bash
   truncate -s 100G disk.img
   ```

1. Create local UEFI boot entry:
   ```bash
   cp /usr/share/qemu/ovmf-x86_64-vars.bin .
   ```

1. Boot a libvirt-backed VM:
   > **NOTE:** This procedure uses a libvirt VM. Other virtualization methods or physical nodes should also work.
   ```bash
   virt-install --name example-mgmt-cluster \
                --ram 22000 \
	            --vcpus 20 \
	            --import \
	            --disk path=disk.img,format=raw \
	            --cdrom "mgmt-cluster.iso" \
	            --boot loader=/usr/share/qemu/ovmf-x86_64-code.bin,loader.readonly=yes,loader.type=pflash,nvram=ovmf-x86_64-vars.bin \
	            --graphics none \
	            --console pty,target_type=serial \
	            --osinfo detect=on,name=sle-unknown \
	            --network default,model=virtio,mac=FE:C4:05:42:8B:01 \
	            --virt-type kvm
   ```

## Accessing Rancher

> **NOTE:** This example creates the VM on a jumphost and accesses it from a working machine.
> Use your judgement regarding which of the below steps to execute depending on your setup.

1. Add `192.168.122.251.sslip.io` entry in `/etc/hosts`:
   > **NOTE:** Do this only once. Multiple runs of the commands will cause duplicate entries.
   ```bash
   echo "127.0.0.1 192.168.122.251.sslip.io" | sudo tee -a /etc/hosts
   ```

1. Open SSH tunnel to the VM:
   > **NOTE:** Interrupting the process will break the tunnel.
   ```bash
   sudo ssh -NT -L 127.0.0.1:443:192.168.122.251:443 <user>@<jumphost>
   ```

1. In a browser of your choosing, open Rancher from the `https://192.168.122.251.sslip.io` URL.

## Enabling Classic Elemental charts and UI extension

1. Enable Rancher extensions repositories under `Extensions -> ⋮ -> Add Rancher Repositories`.

1. Once the list of extensions is available select and install `SUSE OS Management`.

1. From Rancher's left-side menu, navigate to the `local` cluster and install the Classic Elemental charts by selecting `Apps -> Charts -> Elemental (110.0.0+up1.9.2) -> Install Version`.

## Creating a registration endpoint

1. Inside of the `single-node-mgmt-cluster` create the following `MachineRegistration` resource:
```bash
kubectl apply -f - <<'EOF'
apiVersion: elemental.cattle.io/v1beta1
kind: MachineRegistration
metadata:
  name: example-registration
  namespace: fleet-default
spec:
  machineName: "${System Information/Manufacturer}-${System Information/UUID}"
  machineInventoryLabels:
    manufacturer: "${System Information/Manufacturer}"
    productName: "${System Information/Product Name}"
  config:
    elemental:
      reset:
        enabled: true
EOF
```

1. Registration should be available in Rancher under `OS Management -> Registration Endpoints -> example-registration`. Copy the `Registration URL`.

This documentation ends with the copy of the `Registration URL`. Continue to the [phone-home documentation](../phone-home/README.md) for infomration on how to register machines as inventories from this URL.

