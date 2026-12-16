import { forwardRef } from 'react';
import { useLang } from '@rspress/core/runtime';
import {
  Callout as BaseCallout,
  Layout as BaseLayout,
  Link as BaseLink,
  type CalloutProps,
  type LinkProps,
} from '@rspress/core/theme-original';
import { NavIcon } from '@rstackjs/doc-ui/nav-icon';
import { HomeLayout } from './pages';
import '@rstackjs/doc-ui/theme.css';
import './index.scss';

const ZH_CALLOUT_TITLES: Record<CalloutProps['type'], string> = {
  tip: '提示',
  note: '说明',
  info: '说明',
  important: '重要',
  warning: '注意',
  caution: '注意',
  danger: '危险',
  details: '详情',
};

const ZH_PLAYGROUND_RE =
  /^\/zh\/playground(?:\/(?:index(?:\.html)?)?)?(?=[?#]|$)/;

const Callout = ({ type, title, children }: CalloutProps) => {
  const lang = useLang();
  const resolvedTitle =
    title ?? (lang === 'zh' ? ZH_CALLOUT_TITLES[type] : undefined);
  return (
    <BaseCallout type={type} title={resolvedTitle}>
      {children}
    </BaseCallout>
  );
};

// Playground is a single locale-independent route (`/playground/`).
// Rewrite auto-prefixed `/zh/playground/` nav links back to `/playground/`,
// and redirect language-switcher links on `/playground/` to `/zh/`.
const Link = forwardRef<HTMLAnchorElement, LinkProps>(
  ({ href, ...rest }, ref) => {
    let resolvedHref = href;
    if (href && ZH_PLAYGROUND_RE.test(href)) {
      resolvedHref =
        rest.rel === 'alternate'
          ? '/zh/'
          : href.replace(ZH_PLAYGROUND_RE, '/playground/');
    }
    return <BaseLink ref={ref} href={resolvedHref} {...rest} />;
  },
);
Link.displayName = 'Link';

const Layout = () => {
  return <BaseLayout beforeNavTitle={<NavIcon />} />;
};

export { Callout, Layout, Link, HomeLayout };
export * from '@rspress/core/theme-original';
