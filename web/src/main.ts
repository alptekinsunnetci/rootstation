import { createApp } from 'vue'
import App from './App.vue'
import { get, session, type User } from './api'
import { router } from './router'
import './style.css'
import './theme'

get<User>('/me')
  .then((u) => (session.user = u))
  .catch(() => {})
  .finally(() => {
    session.loaded = true
    createApp(App).use(router).mount('#app')
  })
