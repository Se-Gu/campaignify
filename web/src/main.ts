import { createApp } from 'vue'
import App from './App.vue'
import { createAppRouter } from './router.ts'
import '@fontsource-variable/geist'
import './styles.css'

createApp(App).use(createAppRouter()).mount('#app')
