/**
 * Copyright 2026-present raml-dev
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import type { InputFormat } from "$src/lib/components/RequestBuilder/types";
import { collectionStore, collectionStoreState } from "$src/lib/stores/collectionStore.svelte";
import { environmentStoreState } from "$src/lib/stores/environmentStore.svelte";
import { notifications } from "$src/lib/stores/notificationStore";
import { sessionVarsStore } from "$src/lib/stores/sessionVarsStore";
import {
  EMPTY_TAB_LABEL,
  MAX_OPEN_TABS,
  REQUEST_RUNNER_MAX_VISIBLE_RESULTS,
  TAB_STORAGE_KEY
} from "$src/lib/utils/constants";
import { filterInPlace } from "$src/lib/utils/helpers";
import {
  buildResolvedRequestPayload,
  detectResponseFormat,
  getHttpStatusString,
  prettyPrint
} from "$src/lib/utils/http";
import {
  createResolvedVariableEntryMap,
  resolveVariableEntries,
  resolveVariableTokens
} from "$src/lib/utils/variableResolution";
import {
  CancelExecute,
  CancelRunner,
  Execute,
  GenerateCurl,
  GetSessionVars,
  RevealBearerToken,
  RunParallel,
  SaveCurlFile
} from "$wails/go/main/App";
import type { configuration as conf } from "$wails/go/models";
import { collection, exporter, main, runner } from "$wails/go/models";
import { EventsOff, EventsOn } from "$wails/runtime";
import { SvelteDate, SvelteSet } from "svelte/reactivity";

export interface TabHeader {
  id: string;
  key: string;
  value: string;
  enabled: boolean;
  autoInjectedContentType?: boolean;
  injectedContentTypeValue?: string;
}

export interface TabResponse {
  status: number;
  statusText: string;
  time: number;
  headers: Record<string, string>;
  requestHeaders?: Record<string, string>;
  body: string;
}

export interface TabState {
  /** Unique tab id */
  id: string;
  /** null for unsaved requests */
  requestId: string | null;
  collectionName: string | null;
  label: string;
  verb: string;
  /** Unsaved changes indicator */
  isDirty: boolean;
  /** Preview mode: can be replaced by another request if not fixed */
  isPreview: boolean;
  // --- form state preserved across tab switches ---
  url: string;
  body: string;
  bodyFormat: InputFormat;
  headers: TabHeader[];
  auth: collection.AuthConfiguration;
  settings: conf.RequestSettingsOverride;
  preRequestScript: string;
  postResponseScript: string;
  runnerConfig: {
    concurrency: number;
    iterations: number;
    stopOnError: boolean;
  };
  // --- response state preserved across tab switches ---
  response: TabResponse | null;
  requestError: string | null;
  loading: boolean;
  runnerState: {
    running: boolean;
    progress: number;
    stats: runner.RunnerStats | null;
    lastResults: runner.RunnerResult[];
  };
}

interface TabStoreState {
  tabs: TabState[];
  activeTabIndex: number; // -1 when no active tab
  curlExport: "generating" | "saving" | null;
}

export const tabStoreState: TabStoreState = $state(initState());

function stateWithoutTransientSecrets(state: TabStoreState) {
  return {
    activeTabIndex: state.activeTabIndex,
    tabs: state.tabs.map((t) => {
      const tabCopy = {
        ...t,
        auth: {
          ...t.auth,
          bearerToken: undefined
        }
      };
      // @ts-expect-error - runner results are intentionally not persisted
      delete tabCopy.runnerState;
      return tabCopy;
    })
  };
}

function initState() {
  const localStorageData = localStorage.getItem(TAB_STORAGE_KEY);
  if (localStorageData) {
    const state = JSON.parse(localStorageData) as TabStoreState;
    state.curlExport = null;
    // Ensure loading is always false on startup
    state.tabs.forEach((t) => {
      t.auth = normalizeAuthConfiguration(t.auth);
      t.loading = false;
      t.runnerState = {
        running: false,
        progress: 0,
        stats: null,
        lastResults: []
      };
      if (!t.runnerConfig) {
        t.runnerConfig = {
          concurrency: 1,
          iterations: 1,
          stopOnError: false
        };
      }
    });
    // Migrate any bearer token persisted by a previous or development build.
    localStorage.setItem(TAB_STORAGE_KEY, JSON.stringify(stateWithoutTransientSecrets(state)));
    return state;
  }
  return {
    tabs: [],
    activeTabIndex: -1,
    curlExport: null
  } as TabStoreState;
}

/** Get mutable reference to active tab */
export function getActiveTab(): TabState | null {
  if (tabStoreState.activeTabIndex === -1) return null;
  return tabStoreState.tabs[tabStoreState.activeTabIndex];
}

function getTabIndexById(tabId: string): number {
  return tabStoreState.tabs.findIndex((t) => t.id === tabId);
}

function normalizeRequestSettings(
  settings?: conf.RequestSettingsOverride | null
): conf.RequestSettingsOverride {
  if (!settings) return {};
  return {
    timeoutSeconds: settings.timeoutSeconds,
    followRedirects: settings.followRedirects,
    maxRedirects: settings.maxRedirects,
    validateSSL: settings.validateSSL,
    defaultUserAgent: settings.defaultUserAgent,
    proxyUrl: settings.proxyUrl
  };
}

function normalizeAuthConfiguration(
  auth?: collection.AuthConfiguration | null
): collection.AuthConfiguration {
  const mode = auth?.mode || (auth?.enabled ? "oauth2" : "none");
  return {
    enabled: mode === "oauth2",
    mode,
    bearerToken: auth?.bearerToken ?? "",
    bearerTokenId: auth?.bearerTokenId ?? "",
    tokenUrl: auth?.tokenUrl ?? "",
    template: { ...(auth?.template ?? {}) },
    tokenPath: auth?.tokenPath ?? "access_token"
  };
}

export function makeEmptyTab(): TabState {
  const newTab: TabState = {
    id: crypto.randomUUID(),
    requestId: null,
    collectionName: null,
    label: EMPTY_TAB_LABEL,
    verb: "GET",
    isDirty: false,
    isPreview: true,
    url: "",
    body: "",
    bodyFormat: "json",
    headers: [],
    auth: normalizeAuthConfiguration(),
    settings: normalizeRequestSettings(),
    preRequestScript: "",
    postResponseScript: "",
    runnerConfig: {
      concurrency: 1,
      iterations: 1,
      stopOnError: false
    },
    response: null,
    requestError: null,
    loading: false,
    runnerState: {
      running: false,
      progress: 0,
      stats: null,
      lastResults: []
    }
  };
  tabStoreState.tabs.push(newTab);
  tabStoreState.activeTabIndex = tabStoreState.tabs.length - 1;
  storeTabsInLocalStorage();
  return newTab;
}

export function openTab(
  requestId: string,
  collectionName: string,
  meta: {
    label: string;
    verb: string;
    url: string;
    body: string;
    bodyFormat: InputFormat;
    headers: TabHeader[];
    auth?: collection.AuthConfiguration;
    settings: conf.RequestSettingsOverride;
    preRequestScript?: string;
    postResponseScript?: string;
  }
) {
  // 1. If already open, just activate it
  const existingIndex = tabStoreState.tabs.findIndex((t) => t.requestId === requestId);
  if (existingIndex !== -1) {
    tabStoreState.activeTabIndex = existingIndex;
    storeTabsInLocalStorage();
    return;
  }

  // 2. Look for a replaceable tab (isPreview mode)
  const activeTab = getActiveTab();

  let tabIndexToReplace: number | undefined;
  if (activeTab && activeTab.isPreview) {
    tabIndexToReplace = tabStoreState.activeTabIndex;
  } else {
    tabIndexToReplace = tabStoreState.tabs.findIndex((t) => t.isPreview);
  }

  const defaultAuth = normalizeAuthConfiguration();

  if (tabIndexToReplace !== undefined && tabIndexToReplace >= 0) {
    const tab = tabStoreState.tabs[tabIndexToReplace];
    tab.requestId = requestId;
    tab.collectionName = collectionName;
    tab.label = meta.label;
    tab.verb = meta.verb;
    tab.isDirty = false;
    tab.isPreview = true;
    tab.url = meta.url;
    tab.body = meta.body;
    tab.bodyFormat = meta.bodyFormat;
    tab.headers = meta.headers;
    tab.auth = normalizeAuthConfiguration(meta.auth ?? defaultAuth);
    tab.settings = normalizeRequestSettings(meta.settings);
    tab.preRequestScript = meta.preRequestScript ?? "";
    tab.postResponseScript = meta.postResponseScript ?? "";
    tab.runnerConfig = {
      concurrency: 1,
      iterations: 1,
      stopOnError: false
    };
    tab.response = null;
    tab.requestError = null;
    tab.loading = false;
    tab.runnerState = {
      running: false,
      progress: 0,
      stats: null,
      lastResults: []
    };
    tabStoreState.activeTabIndex = tabIndexToReplace;
    storeTabsInLocalStorage();
    return;
  }

  // 3. If no replaceable tab, create a new one (respecting limit)
  if (tabStoreState.tabs.length >= MAX_OPEN_TABS) {
    notifications.warning(`Maximum ${MAX_OPEN_TABS} tabs open. Close a tab to open another.`);
    return;
  }

  const newTab: TabState = {
    id: crypto.randomUUID(),
    requestId,
    collectionName,
    label: meta.label,
    verb: meta.verb,
    isDirty: false,
    isPreview: true,
    url: meta.url,
    body: meta.body,
    bodyFormat: meta.bodyFormat,
    headers: meta.headers,
    auth: normalizeAuthConfiguration(meta.auth ?? defaultAuth),
    settings: normalizeRequestSettings(meta.settings),
    preRequestScript: meta.preRequestScript ?? "",
    postResponseScript: meta.postResponseScript ?? "",
    runnerConfig: {
      concurrency: 1,
      iterations: 1,
      stopOnError: false
    },
    response: null,
    requestError: null,
    loading: false,
    runnerState: {
      running: false,
      progress: 0,
      stats: null,
      lastResults: []
    }
  };
  tabStoreState.tabs.push(newTab);
  tabStoreState.activeTabIndex = tabStoreState.tabs.length - 1;
  storeTabsInLocalStorage();
}

export function closeTab(tabId: string) {
  const idx = getTabIndexById(tabId);
  if (idx === -1) return;
  tabStoreState.tabs.splice(idx, 1);
  if (tabStoreState.activeTabIndex === idx) {
    if (tabStoreState.tabs.length === 0) {
      tabStoreState.activeTabIndex = -1;
    } else {
      tabStoreState.activeTabIndex = Math.max(0, idx - 1);
    }
  } else if (tabStoreState.activeTabIndex > idx) {
    tabStoreState.activeTabIndex--;
  }
  storeTabsInLocalStorage();
}

export function setActiveTab(tabId: string) {
  const idx = getTabIndexById(tabId);
  tabStoreState.activeTabIndex = idx;
}

export function updateTabFormState(
  tabId: string,
  partial: Partial<
    Pick<
      TabState,
      | "url"
      | "body"
      | "bodyFormat"
      | "headers"
      | "auth"
      | "settings"
      | "verb"
      | "label"
      | "isDirty"
      | "preRequestScript"
      | "postResponseScript"
      | "runnerConfig"
    >
  >
) {
  const tab = tabStoreState.tabs.find((t) => t.id === tabId);
  if (tab) {
    Object.assign(tab, partial, {
      isDirty: partial.isDirty ?? true,
      isPreview: false
    });
  }
  storeTabsInLocalStorage();
}

/** Called after a successful save: bind a previously-unsaved tab to a real requestId */
export function bindTabToRequest(
  tabId: string,
  requestId: string,
  collectionName: string,
  label: string
) {
  const tab = tabStoreState.tabs.find((t) => t.id === tabId);
  if (tab) {
    tab.requestId = requestId;
    tab.collectionName = collectionName;
    tab.label = label;
    tab.isDirty = false;
    tab.isPreview = false;
  }
  storeTabsInLocalStorage();
}

export async function saveTab(tabId: string) {
  const tab = tabStoreState.tabs.find((t) => t.id === tabId);
  if (!tab || !tab.requestId || !tab.collectionName) return;

  const collections = collectionStoreState.collections;
  let originalRequest: collection.Request | null = null;
  for (const coll of collections) {
    const found = coll.requests.find((r) => r.id === tab.requestId);
    if (found) {
      originalRequest = found;
      break;
    }
  }

  if (!originalRequest) return;

  const headersObj = tab.headers
    .filter((h) => h.enabled && h.key)
    .reduce((acc, { key, value }) => ({ ...acc, [key]: value }), {} as Record<string, string>);

  try {
    await collectionStore.updateRequest(
      tab.collectionName,
      collection.Request.createFrom({
        ...originalRequest,
        name: tab.label,
        url: tab.url,
        verb: tab.verb,
        body: tab.body,
        headers: headersObj,
        auth: tab.auth,
        settings: tab.settings,
        preRequestScript: tab.preRequestScript,
        postResponseScript: tab.postResponseScript,
        lastUpdateTimestamp: new SvelteDate().toISOString()
      })
    );
    tab.isDirty = false;
    tab.isPreview = false;
  } catch (error) {
    notifications.error("Failed to save request");
    throw error;
  }
  storeTabsInLocalStorage();
}

export function updateTabResponse(
  tabId: string,
  response: TabResponse | null,
  requestError: string | null
) {
  const tab = tabStoreState.tabs.find((t) => t.id === tabId);
  if (tab) {
    tab.response = response;
    tab.requestError = requestError;
    tab.isPreview = false;
  }
  storeTabsInLocalStorage();
}

export function renameTabsByRequestId(requestId: string, label: string) {
  const tab = tabStoreState.tabs.find((t) => t.requestId === requestId);
  if (tab) {
    tab.label = label;
  }
  storeTabsInLocalStorage();
}

/** Keep saved tabs bound to their collection after a successful rename. */
function renameTabsByCollection(currentName: string, newName: string) {
  const affectedTabs = tabStoreState.tabs.filter((tab) => tab.collectionName === currentName);
  if (affectedTabs.length === 0) return;

  for (const tab of affectedTabs) tab.collectionName = newName;
  storeTabsInLocalStorage();
}

/** Remove all tabs belonging to a specific collection */
export function removeTabsByCollection(collectionName: string) {
  const activeTab = tabStoreState.tabs[tabStoreState.activeTabIndex];
  const wasActiveTabBelongingToCollection = activeTab?.collectionName === collectionName;

  filterInPlace(tabStoreState.tabs, (t: TabState) => t.collectionName !== collectionName);

  if (wasActiveTabBelongingToCollection) {
    tabStoreState.activeTabIndex =
      tabStoreState.tabs.length > 0 ? tabStoreState.tabs.length - 1 : -1;
  } else if (activeTab) {
    // Recalculate active index if tabs were removed before it
    tabStoreState.activeTabIndex = tabStoreState.tabs.findIndex((t) => t.id === activeTab.id);
  }

  storeTabsInLocalStorage();
}

/** Remove all tabs referencing any of the provided request IDs */
export function removeTabsByRequests(requestIds: string[]) {
  const activeTab = tabStoreState.tabs[tabStoreState.activeTabIndex];
  const requestIdSet = new SvelteSet(requestIds);
  const wasActiveTabRemoved = activeTab?.requestId && requestIdSet.has(activeTab.requestId);

  filterInPlace(
    tabStoreState.tabs,
    (t: TabState) => !t.requestId || !requestIdSet.has(t.requestId)
  );

  if (wasActiveTabRemoved) {
    tabStoreState.activeTabIndex =
      tabStoreState.tabs.length > 0 ? tabStoreState.tabs.length - 1 : -1;
  } else if (activeTab) {
    tabStoreState.activeTabIndex = tabStoreState.tabs.findIndex((t) => t.id === activeTab.id);
  }

  storeTabsInLocalStorage();
}

export function storeTabsInLocalStorage() {
  localStorage.setItem(
    TAB_STORAGE_KEY,
    JSON.stringify(stateWithoutTransientSecrets(tabStoreState))
  );
}

export async function revealBearerToken(tokenId: string): Promise<string> {
  if (!tokenId) {
    throw new Error("Bearer token is not stored yet");
  }
  return RevealBearerToken(tokenId);
}

/**
 * Close all non-dirty tabs. Called only after all dirty tabs have been resolved.
 */
export function closeNonDirtyTabs(): void {
  tabStoreState.tabs = tabStoreState.tabs.filter((t) => t.isDirty);
  if (tabStoreState.tabs.length === 0) {
    tabStoreState.activeTabIndex = -1;
  } else {
    // Keep active index in bounds
    tabStoreState.activeTabIndex = Math.min(
      tabStoreState.activeTabIndex,
      tabStoreState.tabs.length - 1
    );
  }
  storeTabsInLocalStorage();
}

export async function executeActiveTab() {
  const tab = getActiveTab();
  if (!tab || tab.loading) return;

  tab.loading = true;

  const requestHeaders = tab.headers
    .filter((h) => h.enabled)
    .reduce((acc, { key, value }) => ({ ...acc, [key]: value }), {} as Record<string, string>);

  const authConfig = collection.AuthConfiguration.createFrom({
    ...tab.auth,
    template: { ...(tab.auth.template || {}) }
  });

  const requestOptions = new main.RequestOptions({
    requestId: tab.id,
    body: tab.body,
    headers: requestHeaders,
    method: tab.verb,
    url: tab.url,
    collectionName: tab.collectionName || "",
    auth: authConfig,
    settings: tab.settings,
    preRequestScript: tab.preRequestScript || "",
    postResponseScript: tab.postResponseScript || ""
  });

  try {
    const responseData = await Execute(requestOptions);
    sessionVarsStore.refresh();
    const rawBody = responseData.body ?? "";
    const fmt = detectResponseFormat(responseData.headers ?? {});
    const newResponse: TabResponse = {
      status: responseData.statusCode,
      statusText: getHttpStatusString(responseData.statusCode),
      time: responseData.duration,
      headers: responseData.headers,
      requestHeaders: responseData.requestHeaders,
      body: prettyPrint(rawBody, fmt)
    };
    updateTabResponse(tab.id, newResponse, null);
  } catch (error) {
    const errorMsg = String(error);
    if (errorMsg.includes("context canceled")) {
      updateTabResponse(tab.id, null, "Request cancelled");
    } else {
      updateTabResponse(tab.id, null, errorMsg);
    }
  } finally {
    tab.loading = false;
  }
}

export interface CurlExport {
  preview: string;
  download: () => Promise<void>;
}

async function exportActiveTabCurl(): Promise<CurlExport | undefined> {
  const tab = getActiveTab();
  if (!tab || tabStoreState.curlExport) return;

  tabStoreState.curlExport = "generating";
  try {
    const activeCollection = collectionStoreState.collections.find(
      (collection) => collection.name === tab.collectionName
    );
    const selectedEnvironment = environmentStoreState.environments.find(
      (environment) => environment.name === environmentStoreState.selectedEnvironmentName
    );
    const sessionValues = await GetSessionVars().catch(() => ({}));
    const entries = createResolvedVariableEntryMap(
      resolveVariableEntries({
        sessionValues,
        environmentValues: selectedEnvironment?.values,
        collectionValues: activeCollection?.variables
      })
    );
    const resolveTokens = (value: string) => resolveVariableTokens(value, entries);
    const url = resolveTokens(tab.url);
    const { body, headers } = buildResolvedRequestPayload({
      body: tab.body,
      headers: tab.headers,
      resolveTokens
    });

    const savedRequest = activeCollection?.requests.find((request) => request.id === tab.requestId);
    const cookies = Object.entries(savedRequest?.cookies ?? {});
    if (cookies.length > 0) {
      headers.Cookie = cookies.map(([key, value]) => `${key}=${value}`).join("; ");
    }

    const unresolved = [url, body, ...Object.values(headers)].flatMap((value) =>
      [...value.matchAll(/\{\{([^{}\r\n]+?)\}\}/g)].map((match) => match[1].trim())
    );
    for (const key of new Set(unresolved)) {
      notifications.warning(
        `Placeholder "{{${key}}}" not resolved — no value in Session, Environment, or Collection`
      );
    }

    const request = new exporter.CurlExportRequest({ method: tab.verb, url, headers, body });
    const auth = {
      mode: tab.auth.mode,
      enabled: tab.auth.enabled,
      tokenUrl: resolveTokens(tab.auth.tokenUrl ?? ""),
      template: { ...tab.auth.template },
      tokenPath: tab.auth.tokenPath
    };
    // Include auth even when the local Wails model predates the optional field.
    const exportRequest = Object.assign(request, { auth });
    const preview = await GenerateCurl(exportRequest);
    return { preview, download: () => saveCurlExport(exportRequest) };
  } catch (error) {
    notifications.error("Failed to generate cURL", String(error));
  } finally {
    tabStoreState.curlExport = null;
  }
}

async function saveCurlExport(request: exporter.CurlExportRequest): Promise<void> {
  if (tabStoreState.curlExport) return;
  tabStoreState.curlExport = "saving";
  try {
    const downloadRequest = Object.assign(new exporter.CurlExportRequest(request), request, {
      download: true
    });
    const content = await GenerateCurl(downloadRequest);
    await SaveCurlFile(content, "request.sh");
  } catch (error) {
    notifications.error("Failed to save file", String(error));
  } finally {
    tabStoreState.curlExport = null;
  }
}

export async function cancelActiveTab() {
  const tab = getActiveTab();
  if (!tab || !tab.loading) return;

  try {
    await CancelExecute(tab.id);
  } catch (error) {
    notifications.error("Failed to cancel request", String(error));
  }
}

export async function startRunnerActiveTab() {
  const tab = getActiveTab();
  if (!tab || tab.runnerState.running) return;

  tab.runnerState.running = true;
  tab.runnerState.progress = 0;
  tab.runnerState.stats = null;
  tab.runnerState.lastResults = [];

  const requestHeaders = tab.headers
    .filter((h) => h.enabled)
    .reduce((acc, { key, value }) => ({ ...acc, [key]: value }), {} as Record<string, string>);

  const requestOptions = new main.RequestOptions({
    body: tab.body,
    headers: requestHeaders,
    method: tab.verb,
    url: tab.url,
    collectionName: tab.collectionName || "",
    auth: collection.AuthConfiguration.createFrom({
      ...tab.auth,
      template: { ...(tab.auth.template || {}) }
    }),
    settings: tab.settings,
    preRequestScript: tab.preRequestScript || "",
    postResponseScript: tab.postResponseScript || ""
  });

  try {
    EventsOn("runner:result", (res: runner.RunnerResult) => {
      tab.runnerState.lastResults = [res, ...tab.runnerState.lastResults].slice(
        0,
        REQUEST_RUNNER_MAX_VISIBLE_RESULTS
      );
      tab.runnerState.progress = Math.min(
        100,
        (tab.runnerState.lastResults.length / tab.runnerConfig.iterations) * 100
      );
    });

    tab.runnerState.stats = await RunParallel(
      requestOptions,
      tab.runnerConfig.concurrency,
      tab.runnerConfig.iterations,
      tab.runnerConfig.stopOnError
    );
  } catch (err) {
    console.error("Runner failed", err);
  } finally {
    tab.runnerState.running = false;
    EventsOff("runner:result");
  }
}

export async function cancelRunnerActiveTab() {
  try {
    await CancelRunner();
  } catch (err) {
    console.error("Failed to stop runner", err);
  }
}

export const tabStore = {
  makeEmptyTab,
  openTab,
  closeTab,
  closeNonDirtyTabs,
  setActiveTab,
  updateTabFormState,
  bindTabToRequest,
  saveTab,
  updateTabResponse,
  renameTabsByRequestId,
  renameTabsByCollection,
  removeTabsByCollection,
  removeTabsByRequests,
  storeTabsInLocalStorage,
  revealBearerToken,
  executeActiveTab,
  exportActiveTabCurl,
  cancelActiveTab,
  startRunnerActiveTab,
  cancelRunnerActiveTab
};
