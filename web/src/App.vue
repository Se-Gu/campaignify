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
/* Minimal on purpose: later waves design the UI. */
body {
  margin: 0;
  font-family: system-ui, sans-serif;
}
.app-header {
  padding: 1rem 1.5rem;
  border-bottom: 1px solid #ddd;
}
.app-name {
  font-weight: 600;
  color: inherit;
  text-decoration: none;
}
.app-main {
  padding: 1.5rem;
}
</style>
