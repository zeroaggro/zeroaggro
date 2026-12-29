import type { RouteLocationNormalizedLoaded, RouteRecordRaw } from 'vue-router';

/**
 * The cloud's logged-out screens (approved mockup docs/mockups/zeroaggro-account.html, a + c).
 * Root.vue renders them instead of the sign-in view while nobody is signed in on a cloud server;
 * a signed-in browser (unless the route sets `meta.alsoSignedIn`), fixture mode and the relay are
 * sent to `/`. Each record carries `meta.loggedOut`. Forgot and reset password (#81) also set
 * `meta.alsoSignedIn`: the change-password card and a mailed link reach them while signed in.
 * The paths are static, so they outrank `/:projectId`.
 */
declare module 'vue-router' {
  interface RouteMeta {
    /** A logged-out screen (publicRoutes). */
    loggedOut?: boolean;
    /**
     * The screen also renders, outside the dashboard, while someone is signed in on the cloud
     * (e.g. #81's forgot and reset password, reached from the change-password card or a mail).
     */
    alsoSignedIn?: boolean;
  }
}

export const PUBLIC_ROUTE = {
  register: 'register',
  verify: 'verify',
  resendVerification: 'resend-verification',
  forgotPassword: 'forgot-password',
  resetPassword: 'reset-password',
} as const;

export const publicRoutes: RouteRecordRaw[] = [
  { path: '/register', name: PUBLIC_ROUTE.register, component: () => import('../views/auth/RegisterView.vue'), meta: { loggedOut: true } },
  {
    path: '/verify',
    alias: '/verify-email',
    name: PUBLIC_ROUTE.verify,
    component: () => import('../views/auth/VerifyEmailView.vue'),
    meta: { loggedOut: true },
  },
  {
    path: '/resend-verification',
    name: PUBLIC_ROUTE.resendVerification,
    component: () => import('../views/auth/ResendVerificationView.vue'),
    meta: { loggedOut: true },
  },
  {
    path: '/forgot-password',
    name: PUBLIC_ROUTE.forgotPassword,
    component: () => import('../views/ForgotPasswordView.vue'),
    meta: { loggedOut: true, alsoSignedIn: true },
  },
  {
    path: '/reset-password',
    name: PUBLIC_ROUTE.resetPassword,
    component: () => import('../views/ResetPasswordView.vue'),
    meta: { loggedOut: true, alsoSignedIn: true },
  },
];

/** True for a logged-out screen's route. */
export function isPublicRoute(route: Pick<RouteLocationNormalizedLoaded, 'meta'>): boolean {
  return route.meta.loggedOut === true;
}
