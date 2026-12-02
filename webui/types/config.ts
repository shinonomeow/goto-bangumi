import type { TupleToUnion } from './utils';

/** 下载方式 */
export type DownloaderType = ['qbittorrent', 'clouddrive2'];
/** rss parser 语言 */
export type RssParserLang = ['zh', 'en', 'jp'];
/** 重命名方式 */
export type RenameMethod = ['normal', 'pn', 'advanced', 'none'];
/** 代理类型 */
export type ProxyType = ['http', 'https', 'socks5'];
/** 通知类型 */
export type NotificationType = ['telegram', 'server-chan', 'bark', 'wecom'];

export interface Program {
  rss_time: number;
  webui_port: number;
  debug_enable: boolean;
}

export interface Downloader {
  type: TupleToUnion<DownloaderType>;
  host: string;
  token: string;
  path: string;
  media_path: string;
  ssl: boolean;
}

export interface RssParser {
  enable: boolean;
  language: TupleToUnion<RssParserLang>;
  mikan_custom_url: string;
  tmdb_api_key: string;
  include: Array<string>;
  filter: Array<string>;
}

export interface Rename {
  enable: boolean;
  eps_complete: boolean;
  rename_method: TupleToUnion<RenameMethod>;
  year: boolean;
  group: boolean;
}

export interface Proxy {
  enable: boolean;
  type: TupleToUnion<ProxyType>;
  host: string;
  port: number;
  username: string;
  password: string;
}

export interface Notification {
  enable: boolean;
  type: TupleToUnion<NotificationType>;
  token: string;
  chat_id: string;
}

export interface Config {
  program: Program;
  downloader: Downloader;
  rss_parser: RssParser;
  rename: Rename;
  proxy: Proxy;
  notification: Notification;
}

export const initConfig: Config = {
  program: {
    rss_time: 600,
    webui_port: 7892,
    debug_enable: false,
  },
  downloader: {
    type: 'qbittorrent',
    host: '',
    token: '',
    path: '',
    media_path: '',
    ssl: false,
  },
  rss_parser: {
    enable: true,
    language: 'zh',
    mikan_custom_url: 'mikanani.me',
    tmdb_api_key: '',
    include: [],
    filter: [],
  },
  rename: {
    enable: true,
    eps_complete: false,
    rename_method: 'advanced',
    year: false,
    group: false,
  },
  proxy: {
    enable: false,
    type: 'http',
    host: '',
    port: 0,
    username: '',
    password: '',
  },
  notification: {
    enable: false,
    type: 'telegram',
    token: '',
    chat_id: '',
  },
};
