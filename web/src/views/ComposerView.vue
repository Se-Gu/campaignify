<script setup lang="ts">
defineProps<{ id?: string }>()
</script>

<template>
  <section>
    <h1>{{ id ? 'Campaign' : 'New campaign' }}</h1>
  </section>
</template>
