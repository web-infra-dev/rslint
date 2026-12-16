import { useLang } from '@rspress/core/runtime';
import {
  Callout as BaseCallout,
  Layout as BaseLayout,
  type CalloutProps,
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

const Layout = () => {
  return <BaseLayout beforeNavTitle={<NavIcon />} />;
};

export { Callout, Layout, HomeLayout };
export * from '@rspress/core/theme-original';
