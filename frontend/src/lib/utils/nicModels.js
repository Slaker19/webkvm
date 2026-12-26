/** The network adapters a KVM machine can have, named in the user's language. */
export function nicModels(t) {
  return [
    { value: 'virtio', label: t('vmCreate.networkVirtioRec') },
    { value: 'e1000e', label: t('vmCreate.networkE1000e') },
    { value: 'e1000', label: t('vmCreate.networkE1000') },
    { value: 'rtl8139', label: t('vmCreate.networkRtl8139') },
    { value: 'pcnet', label: t('vmCreate.networkPcnet') },
  ];
}
