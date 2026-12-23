<script setup lang="ts">
import { RouterLink, RouterView } from 'vue-router'
</script>

<template>
  <header class="app-header">
    <RouterLink to="/" class="app-name">Campaign Composer</RouterLink>
  </header>
  <main class="app-main">
    <RouterView />
  </main>
</template>

<style>
/* Shared tokens and base styles are in styles.css. */
.app-header {
  padding: var(--space-4) var(--space-5);
  border-bottom: 1px solid var(--line);
  background: var(--surface);
}
.app-name {
  font-weight: 700;
  color: inherit;
  text-decoration: none;
}
.app-main {
  max-width: 880px;
  margin: 0 auto;
  padding: var(--space-6) var(--space-5);
}
</style>
