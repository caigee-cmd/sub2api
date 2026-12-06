<template>
  <div class="border-t pt-4" data-testid="model-daily-limits-field">
    <div class="mb-3 flex items-start justify-between gap-3">
      <div>
        <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t("admin.groups.modelDailyLimits.title") }}
        </label>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t("admin.groups.modelDailyLimits.hint") }}
        </p>
      </div>
      <button
        type="button"
        data-testid="model-daily-limits-add"
        class="flex shrink-0 items-center gap-1 rounded bg-primary-600 px-3 py-1.5 text-sm font-medium text-white transition-colors hover:bg-primary-700 disabled:opacity-40"
        :disabled="rows.length >= MODEL_DAILY_LIMIT_MAX_RULES"
        @click="addRow"
      >
        <Icon name="plus" size="sm" />
        {{ t("admin.groups.modelDailyLimits.add") }}
      </button>
    </div>

    <p
      v-if="rows.length === 0"
      class="rounded-lg border border-dashed border-gray-300 px-3 py-4 text-center text-xs text-gray-500 dark:border-dark-500 dark:text-gray-400"
    >
      {{ t("admin.groups.modelDailyLimits.empty") }}
    </p>

    <div v-else class="space-y-3">
      <div
        v-for="(row, index) in rows"
        :key="index"
        data-testid="model-daily-limits-row"
        class="rounded-lg border border-gray-200 p-3 dark:border-dark-600"
      >
        <div class="flex items-start gap-2">
          <div class="min-w-0 flex-1">
            <label class="input-label">{{ t("admin.groups.modelDailyLimits.model") }}</label>
            <input
              v-model="row.model"
              type="text"
              class="input"
              :placeholder="t('admin.groups.modelDailyLimits.modelPlaceholder')"
            />
          </div>
          <button
            type="button"
            class="mt-6 rounded p-1.5 text-gray-400 hover:bg-gray-100 hover:text-red-500 dark:hover:bg-dark-600"
            :aria-label="t('admin.groups.modelDailyLimits.remove')"
            @click="removeRow(index)"
          >
            <Icon name="trash" size="sm" />
          </button>
        </div>
        <div class="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-2">
          <div>
            <label class="input-label">{{ t("admin.groups.modelDailyLimits.requests") }}</label>
            <input
              v-model="row.requests"
              type="number"
              min="0"
              step="1"
              class="input"
              :placeholder="t('admin.groups.modelDailyLimits.noLimit')"
            />
          </div>
          <div>
            <label class="input-label">{{ t("admin.groups.modelDailyLimits.tokens") }}</label>
            <input
              v-model="row.tokens"
              type="number"
              min="0"
              step="1"
              class="input"
              :placeholder="t('admin.groups.modelDailyLimits.noLimit')"
            />
          </div>
        </div>
        <div class="mt-2">
          <label class="input-label">{{ t("admin.groups.modelDailyLimits.message") }}</label>
          <input
            v-model="row.message"
            type="text"
            class="input"
            :maxlength="MODEL_DAILY_LIMIT_MAX_MESSAGE_LEN"
            :placeholder="t('admin.groups.modelDailyLimits.messagePlaceholder')"
          />
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from "vue-i18n";
import Icon from "@/components/icons/Icon.vue";
import {
  MODEL_DAILY_LIMIT_MAX_MESSAGE_LEN,
  MODEL_DAILY_LIMIT_MAX_RULES,
  type ModelDailyLimitRow,
} from "@/views/admin/groupModelDailyLimits";

// rows 由父组件持有（reactive 数组）。行内字段通过 v-model 直接编辑，
// 增删行通过事件交给父组件，避免直接改 prop。父组件提交前用
// validateModelDailyLimitRows / buildModelDailyLimitsConfig 处理。
defineProps<{ rows: ModelDailyLimitRow[] }>();
const emit = defineEmits<{
  add: [];
  remove: [index: number];
}>();

const { t } = useI18n();

const addRow = () => emit("add");
const removeRow = (index: number) => emit("remove", index);
</script>
