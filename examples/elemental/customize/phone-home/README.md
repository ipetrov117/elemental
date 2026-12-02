# Steps

# Prepare the butane.yaml file

Run the `gen-butane.sh` with the registartion URL you copied when setting up the [management cluster](../single-node-mgmt-cluster/README.md):

```bash
./gen-butane.sh https://192.168.122.251.sslip.io/elemental/registration/<ID>
```

Alternatively if Rancher is not accessible directly via URL from the machine you can provide the registration via file or stdin:

```bash
# via file
./gen-butane.sh reg-file.yaml

# via stdin
echo 'elemental:
  registration:
    url: https://192.168.122.15.sslip.io/elemental/registration/xtcpndh7...
    ca-cert: |-
      -----BEGIN CERTIFICATE-----
      MIIBvT...
      -----END CERTIFICATE-----' | ./gen-butane.sh -
```

# Customizing the Image

1. Export necessary variables:
   ```bash
   export ELEMENTAL_REPO_ROOT=<cloned_repo_root>
   export CONFIG_DIR=$ELEMENTAL_REPO_ROOT/examples/elemental/customize/phone-home
   ```

1. Fetch upstream tags:
   ```bash
   cd "$ELEMENTAL_REPO_ROOT"
   git remote add upstream https://github.com/SUSE/elemental.git
   git fetch upstream --tags
   ```

1. Build local `elemental3` binary:
   ```bash
   make -C $ELEMENTAL_REPO_ROOT build/elemental3
   ```
1. Produce the customized ISO image:
   > **NOTE:** This doc will use ISOs throughout, but all steps should also
   > work with RAW images as well.
   ```bash
   $ELEMENTAL_REPO_ROOT/build/elemental3 customize --type iso --config-dir $CONFIG_DIR --output "$CONFIG_DIR/phone-home.iso"
   ```

## Booting the Environment

1. Create a disk image:
   ```bash
   truncate -s 50G disk.img
   ```

1. Create local UEFI boot entry:
   ```bash
   cp /usr/share/qemu/ovmf-x86_64-vars.bin .
   ```

1. Boot a libvirt-backed VM:
   > **NOTE:** This procedure uses a libvirt VM. Other virtualization methods or physical nodes should also work.
   ```bash
   virt-install --name phone-home-machine1 \
                --ram 20000 \
                --vcpus 20 \
                --import \
                --disk path=disk.img,format=raw \
                --cdrom "phone-home.iso" \
                --boot loader=/usr/share/qemu/ovmf-x86_64-code.bin,loader.readonly=yes,loader.type=pflash,nvram=ovmf-x86_64-vars.bin \
                --graphics none \
                --console pty,target_type=serial \
                --osinfo detect=on,name=sle-unknown \
                --network default,model=virtio \
                --virt-type kvm
   ```

Once the machine boots it will automatically be registered inside Rancher under `OS Management -> Inventory of Machines`. From here you can proceed to boot your RKE2 cluster.

## Troubleshooting

1. Check that the `phone-home` sysext is merged:
   ```bash
   systemd-sysext status
   ```

1. Look at the `elemental-register-systemd` unit status and logs:
   ```bash
   systemctl status elemental-register-systemd
   journalctl -b -u elemental-register-systemd
   ```

1. Ensure that the agent directory is present:
   ```bash
   ls -l /etc/rancher/elemental/agent/
   ```

1. Check the status of the `elemental-system-agent`:
   ```bash
   systemctl status elemental-system-agent 
   ```
