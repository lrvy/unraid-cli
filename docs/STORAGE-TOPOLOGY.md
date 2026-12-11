# Array, slot and pool operation evidence

The gateway requires an explicit confirmation and a list of stable disk IDs in `members` for these writes. The native adapter determines the participants independently from emhttp state. A request must match the entire native set, including any parity disk involved in formatting an array member and all members of an unmountable pool. Additional target grants identify array slots, pools and host-wide operations. The agent checks the approved generation again before dispatch and verifies the surrounding assignments during readback.

| Operation | Native request | Completion evidence in the fixture |
| --- | --- | --- |
| `storage.array.maintenance_mode.start` | `cmdStart`, `startMode=Maintenance`, current `startState` | Started array in Maintenance mode. Disk status and kernel mounts agree that managed filesystems are unmounted. |
| `storage.array.new_config` | `cmdInit` and requested `preserveArray` / `preserveCache` flags | Stopped filesystems, `NEW_ARRAY`, a changed superblock file generation and observed slot retention or clearing |
| `storage.disk.slot.assign` | `changeDevice=apply`, indexed `slotId` and verified unassigned ID | Same slot index, stable ID and kernel device after assignment |
| `storage.disk.slot.unassign` | Indexed `slotId` set to an empty string | The same indexed slot is empty |
| `storage.disk.format` | `cmdFormat`, `startState` and current `unmountable_mask` | All eligible filesystem roots mounted on the expected disks |
| `storage.disk.clear` | `cmdCheckClear` for an idle native clear operation | Active native clear and current position for the bound array generation |
| `storage.disk.rebuild.start` | `cmdCheckSync` for pending data reconstruction | Active data reconstruction and current native position |
| `storage.disk.rebuild.cancel` | `cmdCheckCancel` for the current reconstruction | Native operation and position are inactive |
| `storage.disk.wipe` | `cmdWipefs` with the verified data slot | No remaining signatures on the physical disk and its partitions |
| `storage.pool.create` | `changeSlots=apply` with a new name and slot count | Exact requested set of empty slots in the new data pool |
| `storage.pool.remove` | `changeSlots=apply` with zero slots for an empty pool | Requested pool removed, neighboring assignments preserved |
| `storage.pool.erase` | `cmdWipefs` with the approved offline pool name | The physical members were unmounted and every member's signatures are gone |
| `storage.pool.disk.assign` | `changeDevice=apply` with the pool slot's numeric index and verified disk ID | The designated pool slot has the expected disk and the other slots retain their assignments |
| `storage.pool.disk.unassign` | Empty indexed `slotId` for the designated member | Empty slot and unchanged neighboring assignments |

Native fixtures cover all 14 operations in `TestStorageTopologyNativeForms` and `TestStorageTopologyRefusesFalseReadback`. Additional tests exercise omitted global format participants, boot pools, an OS device name reused by a different disk, mounted devices and block holders. The authenticated `TestDomainActions` cases remove each required grant in turn, invalidate an approved generation and replay the durable receipt.

The start receipts for clearing and reconstruction confirm that the native operation is running. Reaching its final disposition requires subsequent observation. Pool creation here covers ordinary data pools. Dedicated boot-pool creation includes a separate partitioning and bootloader workflow. On the installed 7.4.1 guest, real emcmd created an empty two-slot pool and removed it. The internal flash slot moved from 31 to 33 and back. Both protected logical boot records kept their stable device identities. The readback permits only the verified displacement of subsequent pool or flash indexes and verifies the names, order and devices of every neighboring slot. Other destructive topology operations require separate installed evidence.

On internal-boot systems, maintenance mode leaves the dedicated boot pool mounted. The Agent recognizes that pool only when its `boot` and `flash` entries identify the same protected device. It checks both assignments and the boot filesystem state after the operation. New Config on this layout requires `preserve_pools: true`. These paths have native fixture coverage. Installed array-start and New Config evidence is pending.

Upstream sources for the native commands, scope and state checks are the [array operations page](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/ArrayOperation.page), [new configuration page](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/NewConfig.page), [slot selector](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/nchan/device_list), [pool creation page](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/CacheDevices.page) and [device management page](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/DeviceInfo.page).
