<script setup lang="ts">
import { Send } from '@lucide/vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'

const route = useRoute()

// A same-page anchor would add a history entry the router then has to handle;
// moving focus does the job.
function skipToContent() {
  document.getElementById('main')?.focus()
}
</script>

<template>
  <a href="#main" class="skip-link" @click.prevent="skipToContent">Skip to content</a>
  <header class="app-header">
    <RouterLink to="/" class="brand" aria-label="Campaignify, all campaigns">
      <Send :size="24" :stroke-width="2.25" aria-hidden="true" />
      <span>Campaignify</span>
    </RouterLink>
    <span class="divider" aria-hidden="true" />
    <nav aria-label="Main">
      <RouterLink to="/" class="nav-link">Campaigns</RouterLink>
    </nav>
  </header>
  <main id="main" class="app-main" :class="{ wide: route.meta.wide === true }" tabindex="-1">
    <RouterView />
  </main>
</template>

<style>
/* Shared tokens and base styles are in styles.css. */
.app-header {
  height: var(--header-height);
  display: flex;
  align-items: center;
  gap: var(--space-5);
  padding: 0 var(--space-5);
  border-bottom: 1px solid var(--line);
  background: var(--surface);
}
.brand {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--text-lg);
  font-weight: 700;
  letter-spacing: -0.035em;
  color: var(--ink);
  text-decoration: none;
}
.brand svg {
  transform: translateY(1px);
}
.divider {
  width: 1px;
  height: 24px;
  background: var(--line-strong);
}
.nav-link {
  font-size: var(--text-md);
  color: var(--ink);
  text-decoration: none;
}
.nav-link:hover {
  text-decoration: underline;
}
.app-main {
  max-width: calc(var(--content-width) + 2 * var(--space-6));
  margin: 0 auto;
  padding: var(--space-7) var(--space-6);
}
/* Full-width screens (the review page) lay out their own columns. */
.app-main.wide {
  max-width: none;
  padding: 0;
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
  border-radius: var(--radius-sm);
  background: var(--ink);
  color: var(--surface);
}
.skip-link:focus {
  top: var(--space-3);
}
@media (max-width: 520px) {
  .app-header {
    padding: 0 var(--space-4);
    gap: var(--space-4);
  }
  .app-main {
    padding: var(--space-5) var(--space-4);
  }
}
</style>
