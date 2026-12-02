<script lang="ts" setup>
import type { Rename, RenameMethod } from '#/config';
import type { SettingItem } from '#/components';

const { t } = useMyI18n();
const { getSettingGroup } = useConfigStore();

const rename = getSettingGroup('rename');
const renameMethod: RenameMethod = ['normal', 'pn', 'advanced', 'none'];

const items: SettingItem<Rename>[] = [
  {
    configKey: 'enable',
    label: () => t('config.manage_set.enable'),
    type: 'switch',
  },
  {
    configKey: 'rename_method',
    label: () => t('config.manage_set.method'),
    type: 'select',
    prop: {
      items: renameMethod,
    },
    bottomLine: true,
  },
  {
    configKey: 'eps_complete',
    label: () => t('config.manage_set.eps'),
    type: 'switch',
  },
  {
    configKey: 'year',
    label: () => t('config.manage_set.year'),
    type: 'switch',
  },
  {
    configKey: 'group',
    label: () => t('config.manage_set.group_tag'),
    type: 'switch',
  },
];
</script>

<template>
  <ab-fold-panel :title="$t('config.manage_set.title')">
    <div space-y-12>
      <ab-setting
        v-for="i in items"
        :key="i.configKey"
        v-bind="i"
        v-model:data="rename[i.configKey]"
      ></ab-setting>
    </div>
  </ab-fold-panel>
</template>
