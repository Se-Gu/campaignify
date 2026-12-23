<script setup lang="ts">
import { RouterLink, RouterView } from 'vue-router'

// A same-page anchor would add a history entry the router then has to handle;
// moving focus does the job.
function skipToContent() {
  document.getElementById('main')?.focus()
}
</script>

<template>
  <a href="#main" class="skip-link" @click.prevent="skipToContent">Skip to content</a>
  <header class="app-header">
    <RouterLink to="/" class="app-name">Campaign Composer</RouterLink>
  </header>
  <main id="main" class="app-main" tabindex="-1">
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
  color: var(--ink);
  text-decoration: none;
}
.app-name:hover {
  color: var(--accent);
}
.app-main {
  max-width: 880px;
  margin: 0 auto;
  padding: var(--space-6) var(--space-5);
}
.app-main:focus {
  outline: none;
}
.skip-link {
  position: absolute;
  left: var(--space-3);
  top: -4rem;
  z-index: 20;
  padding: var(--space-2) var(--space-4);
  border-radius: 8px;
  background: var(--ink);
  color: var(--surface);
}
.skip-link:focus {
  top: var(--space-3);
}
@media (max-width: 520px) {
  .app-header {
    padding: var(--space-3) var(--space-4);
  }
  .app-main {
    padding: var(--space-5) var(--space-4);
  }
}
</style>
