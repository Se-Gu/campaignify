<script setup lang="ts">
// Any address the app does not know. The way back is the campaign list.
import { RouterLink } from 'vue-router'
</script>

<template>
  <section class="card" data-role="not-found">
    <h1>Page not found</h1>
    <p class="muted">There is nothing at this address. It may have been mistyped or moved.</p>
    <div class="row">
      <RouterLink to="/" class="btn btn-primary">Back to campaigns</RouterLink>
    </div>
  </section>
</template>

<style scoped>
p {
  margin: 0;
}
</style>
