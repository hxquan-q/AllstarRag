import { createApp } from "vue";
import { createPinia } from "pinia";
import App from "./App.vue";
import router from "./router";
import TDesign from "tdesign-vue-next";
// 引入组件库的少量全局样式变量
import "tdesign-vue-next/dist/tdesign.css";
import "@/assets/theme/theme.css";
// 客户版主题必须在 theme.css 之后加载：同优先级下后加载的 html[data-customer] 规则才能覆盖默认品牌令牌。
import "@/assets/theme/brand.css";
// 客户版移动端公共样式（T01 骨架）：同样全部挂在 html[data-customer="true"] 下，
// 并且页面规则再包一层 max-width: 1023px，管理端不会命中。
import "@/assets/theme/customer-mobile.css";
// 客户版容器动效（AC-27）。同样全部挂在 html[data-customer="true"] 下，
// 放在 brand.css 之后只是保持「客户版样式成组、后加载」的阅读顺序。
import "@/assets/theme/customer-motion.css";
import "@/assets/theme/tdesign-overrides.less";
import "@/assets/dropdown-menu.less";
import "@/components/css/chat-hljs-dark.less";
import "@/components/css/assistant-page-fill.less";
// vue-virtual-scroller ships its own tiny stylesheet — required for
// RecycleScroller/DynamicScroller to size their viewport correctly.
// Without it the scroller computes 0 height and renders no items.
import "vue-virtual-scroller/dist/vue-virtual-scroller.css";
import i18n from "./i18n";
import { initTheme } from "@/composables/useTheme";
import { initFont } from "@/composables/useFont";
import { brandConfig, initCustomerBrandTheme, applyDocumentBrand } from "@/brand";
import { installTDesignIconOfflineGuard } from "@/utils/tdesign-icon-offline";
import { installAutofillGuard } from "@/utils/disable-autofill";
import { useAuthStore, persistLoginResponseToStore } from "@/stores/auth";
import { loginWithYunzhijia } from "@/api/auth";
import { bootstrapYunzhijiaLogin } from "@/utils/yunzhijiaLogin";
import YunzhijiaLoginError from "@/views/auth/YunzhijiaLoginError.vue";
import { defaultLandingPath } from "@/config/customerAccess";

// 必须在 Vue 组件挂载之前执行，避免 tdesign-icons 运行时请求 tdesign.gtimg.com
installTDesignIconOfflineGuard();

initTheme();
initFont();
// 启动即写入品牌变量（所有角色），保障首帧与角色未判页面（如 onboarding）也跟随品牌色；
// 这里不设置 data-customer，登录页与登录后的角色判定分别由 T03 / T04 决定。
initCustomerBrandTheme();

// 云之家 ticket 登录失败时不进入主应用（旧会话已清空），单独挂一个错误页。
function mountYunzhijiaLoginError(error: unknown, pinia: ReturnType<typeof createPinia>) {
  applyDocumentBrand({ customer: true });
  const errorApp = createApp(YunzhijiaLoginError, { error });
  errorApp.use(pinia);
  errorApp.use(i18n);
  errorApp.mount("#app");
}

async function bootstrap() {
  // 首帧标题先写成品牌名：硬刷新 / 直达 onboarding、workspace 时不再停留或闪烁 WeKnora（AC-3）。
  // 系统管理员标签页同样是品牌名，后续守卫不再还原成 WeKnora。
  document.title = brandConfig.productName;
  const app = createApp(App);

  // 全局错误处理：捕获未处理的组件错误，防止白屏
  app.config.errorHandler = (err, instance, info) => {
    console.error("[WeKnora] Unhandled Vue error:", err, "\nComponent:", instance, "\nInfo:", info);
  };

  app.use(TDesign);
  const pinia = createPinia();
  app.use(pinia);

  // 云之家 ticket 登录必须先于 refreshFromAuthMe / app.use(router)：
  // 读 ticket → 立即清理地址栏 → 清旧会话 → POST 换票。失败只展示错误页。
  const authStore = useAuthStore();
  const yzjBoot = await bootstrapYunzhijiaLogin({
    login: loginWithYunzhijia,
    persist: (response) => persistLoginResponseToStore(authStore, response),
    clearSession: () => authStore.logout(),
    applyLocale: (locale) => {
      i18n.global.locale.value = locale;
      localStorage.setItem("locale", locale);
    },
  });

  if (yzjBoot.kind === "error") {
    mountYunzhijiaLoginError(yzjBoot.error, pinia);
    return;
  }

  // Capabilities (can_create_tenant, auto_accept_invitation) are not cached
  // in localStorage — reconcile once before first paint when a session exists.
  // B4：云之家登录成功（kind === "success"）同样要先对账 /auth/me，否则首屏
  // 会闪多空间外壳；error 分支已在上方展示错误页返回，只剩 none/success。
  if ((yzjBoot.kind === "none" || yzjBoot.kind === "success")
    && localStorage.getItem("weknora_token")) {
    try {
      await authStore.refreshFromAuthMe();
    } catch {
      // best-effort; capabilities stay at defaults until the next refresh
    }
  }

  app.use(router);
  app.use(i18n);

  // 云之家登录成功：云之家员工是 viewer，直接进入客户侧首页。
  if (yzjBoot.kind === "success") {
    await router.replace(defaultLandingPath(authStore, "/onboarding/workspace"));
  }

  // 等首屏路由（含导航守卫、Lite 自动登录）完成后再挂载，避免先闪默认页再跳转
  await router.isReady();
  app.mount("#app");
  installAutofillGuard();
}

bootstrap();
