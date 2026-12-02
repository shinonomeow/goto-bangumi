<script lang="ts" setup>
import type { Program } from '#/config';
import type { SettingItem } from '#/components';

const { t } = useMyI18n();
const { getSettingGroup } = useConfigStore();

const program = getSettingGroup('program');

const programItems: SettingItem<Program>[] = [
  {
    configKey: 'rss_time',
    label: () => t('config.normal_set.rss_interval'),
    type: 'input',
    css: 'w-72',
    prop: {
      type: 'number',
      placeholder: '600',
    },
  },
  {
    configKey: 'webui_port',
    label: () => t('config.normal_set.web_port'),
    type: 'input',
    css: 'w-72',
    prop: {
      type: 'number',
      placeholder: '7892',
    },
    bottomLine: true,
  },
  {
    configKey: 'debug_enable',
    label: () => t('config.normal_set.debug'),
    type: 'switch',
  },
];
</script>

<template>
  <ab-fold-panel :title="$t('config.normal_set.title')">
    <div space-y-12>
      <ab-setting
        v-for="i in programItems"
        :key="i.configKey"
        v-bind="i"
        v-model:data="program[i.configKey]"
      ></ab-setting>
    </div>
  </ab-fold-panel>
</template>
