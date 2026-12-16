import { useI18n } from '@rspress/core/runtime';
import styles from './Copyright.module.scss';

export const CopyRight = () => {
  const t = useI18n<typeof import('i18n')>();

  return (
    <footer className={styles.copyRight}>
      <div className={styles.copyRightInner}>
        <div className={styles.copyRightText}>
          <p className="mb-2">{t('copyrightLicense')}</p>
          <p>© 2024-present ByteDance Inc.</p>
        </div>
      </div>
    </footer>
  );
};
