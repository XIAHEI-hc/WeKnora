import { createApp } from 'vue'
import { createPinia } from 'pinia'
import TDesign from 'tdesign-vue-next'
import i18n from '@/i18n'
import router from './router'
import NativeProjectRoot from './NativeProjectRoot.vue'
import './workbench.css'
import 'tdesign-vue-next/dist/tdesign.css'
import '@/assets/theme/theme.css'
import '@/assets/theme/tdesign-overrides.less'
import '@/assets/dropdown-menu.less'
// Upstream replaced the dark-only token stylesheet with theme variables
// (chat-hljs-theme.less) plus the shared chat-markdown.less mixin that botmsg
// already imports, so the workbench only needs the variables.
import '@/components/css/chat-hljs-theme.less'
import 'vue-virtual-scroller/dist/vue-virtual-scroller.css'
import { installTDesignIconOfflineGuard } from '@/utils/tdesign-icon-offline'

installTDesignIconOfflineGuard()
const app = createApp(NativeProjectRoot)
app.use(TDesign)
app.use(createPinia())
app.use(router)
app.use(i18n)
void router.isReady().then(() => app.mount('#pixlab-workbench'))
