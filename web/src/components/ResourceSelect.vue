<script setup lang="ts">
// Keep Element Plus keyboard, filtering, clearing and multi-select behavior.
// Only the shared resource-picker presentation is customized here.
defineOptions({ inheritAttrs: false })
</script>

<template>
  <el-select v-bind="$attrs" class="oc-resource-select" popper-class="oc-resource-options">
    <slot />
  </el-select>
</template>

<style>
.oc-resource-select {
  width: 100%;
}

.oc-resource-select .el-select__wrapper {
  min-height: 34px;
  padding: 6px 10px;
  border-radius: var(--oc-radius-control);
  background: var(--oc-bg);
  box-shadow: 0 0 0 1px transparent inset;
  transition: background 0.15s, box-shadow 0.15s;
}

.oc-resource-select .el-select__wrapper:hover {
  background: var(--oc-hover);
  box-shadow: 0 0 0 1px var(--oc-border) inset;
}

.oc-resource-select .el-select__wrapper.is-focused {
  background: var(--oc-surface);
  box-shadow: 0 0 0 1px var(--oc-primary) inset;
}

.el-form-item.is-error .oc-resource-select .el-select__wrapper {
  box-shadow: 0 0 0 1px var(--el-color-danger) inset;
}

.oc-resource-select .el-select__wrapper.is-disabled {
  opacity: 0.65;
  background: var(--el-fill-color-light);
}

.oc-resource-options.el-popper {
  padding: 5px;
  border-radius: 9px;
  border-color: var(--oc-border);
  box-shadow: 0 8px 24px #182b461a;
}

.oc-resource-options .el-select-dropdown__list {
  padding: 0;
}

.oc-resource-options .el-select-dropdown__item {
  height: 34px;
  margin: 2px 0;
  padding: 0 10px;
  border-radius: 5px;
  font-size: 13px;
  line-height: 34px;
}

.oc-resource-options .el-select-dropdown__item.is-selected {
  background: var(--oc-selected);
  font-weight: 500;
}

.oc-tree-options .el-tree-node__content {
  --tree-expander-width: 34px;
  height: 34px;
  margin: 2px 0;
  border-radius: 5px;
}

.oc-tree-options .el-tree-node__content > .el-tree-node__expand-icon {
  align-self: stretch;
  flex: 0 0 var(--tree-expander-width);
  width: var(--tree-expander-width);
  height: auto;
  padding: 0;
  border-radius: 5px;
  color: var(--oc-muted);
  transform: none;
}

.oc-tree-options .el-tree-node__expand-icon > svg {
  transition: transform var(--oc-sidebar-fade);
}

.oc-tree-options .el-tree-node__expand-icon.expanded > svg {
  transform: rotate(90deg);
}

.oc-tree-options .el-tree-node__expand-icon:not(.is-leaf):hover {
  background: var(--oc-hover);
}

.oc-tree-options .el-tree-node.is-current > .el-tree-node__content {
  background: var(--oc-selected);
  color: var(--oc-primary);
}

@media (max-width: 900px) {
  .oc-resource-select .el-select__wrapper {
    min-height: 40px;
  }

  .oc-resource-options .el-select-dropdown__item {
    height: auto;
    min-height: 40px;
    padding: 9px 10px;
    line-height: 1.5;
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .oc-tree-options .el-tree-node__content {
    --tree-expander-width: 44px;
    height: auto;
    min-height: 44px;
  }

  .oc-tree-options .el-tree-node__label {
    white-space: normal;
    overflow-wrap: anywhere;
  }
}
</style>
