import {defineConfig} from 'vite'
import vue from '@vitejs/plugin-vue'

// https://vitejs.dev/config/
export default defineConfig({
  plugins: [vue()],
  server: {
    // 开发期只监听真正的源码。
    //
    // dist/ 是构建产物，wailsjs/ 由 `wails dev` 在每次后端重建时重写：
    // 不排掉它们，一次后端重编译就会引起"多出一个文件变更 → 重新转换 → 整页 reload"，
    // 而整页 reload 会让浏览器重新请求全部模块。以前空闲时那 1~2 核的 CPU 就是这么烧的
    // （实测：没有任何客户端连着时 Vite 空闲只有 0.4%）。
    watch: {
      ignored: ['**/dist/**', '**/wailsjs/**']
    }
  }
})
