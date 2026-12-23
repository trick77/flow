import { act, fireEvent, render, screen } from "@testing-library/react";
import type { ComponentType } from "react";

import { resources } from "./i18n/resources";
import { lazyPage, preloadChunks } from "./lazyPage";
import { DrawerContext } from "./shell";

const en = resources.en.shell;

type Props = { name: string };
type Loaded = ComponentType<Props>;

function Hello({ name }: Props) {
  return <p>{`Hello ${name}`}</p>;
}

// show renders a page as the app does, on a narrow screen: the menu button
// is there.
function show(Page: Loaded) {
  return render(
    <DrawerContext.Provider
      value={{ narrow: true, open: false, openDrawer: () => {} }}
    >
      <Page name="owner" />
    </DrawerContext.Provider>,
  );
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("lazyPage", () => {
  it("shows the loading view, then the page with its props", async () => {
    let arrive!: (page: Loaded) => void;
    const load = vi.fn(() => new Promise<Loaded>((done) => (arrive = done)));
    show(lazyPage<Props>(load));
    expect(screen.getByRole("button", { name: en.openSidebar })).toBeVisible();
    expect(screen.queryByText("Hello owner")).toBeNull();
    await act(async () => arrive(Hello));
    expect(await screen.findByText("Hello owner")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: en.openSidebar })).toBeNull();
    expect(load).toHaveBeenCalledTimes(1);
  });

  it("offers a reload when the chunk is gone", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const reload = vi.fn();
    vi.stubGlobal("location", { ...window.location, reload });
    show(lazyPage<Props>(() => Promise.reject(new Error("404"))));
    expect(await screen.findByRole("alert")).toHaveTextContent(en.viewBroken);
    expect(screen.getByRole("button", { name: en.openSidebar })).toBeVisible();
    fireEvent.click(screen.getByRole("button", { name: en.reload }));
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("imports the chunk again on each try", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const load = vi
      .fn<() => Promise<Loaded>>()
      .mockRejectedValueOnce(new Error("offline"))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValue(Hello);
    show(lazyPage<Props>(load));
    const retry = () => screen.findByRole("button", { name: en.tryAgain });
    fireEvent.click(await retry());
    // The loading view in between, then the second failure.
    expect(screen.queryByRole("alert")).toBeNull();
    fireEvent.click(await retry());
    expect(await screen.findByText("Hello owner")).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(3);
  });

  it("imports the chunk again when the page is opened again", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const load = vi
      .fn<() => Promise<Loaded>>()
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValue(Hello);
    const Page = lazyPage<Props>(load);
    const { unmount } = show(Page);
    await screen.findByRole("alert");
    expect(load).toHaveBeenCalledTimes(1);
    unmount();
    show(Page);
    expect(await screen.findByText("Hello owner")).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(2);
  });
});

describe("preloadChunks", () => {
  it("loads every registered chunk once, and a page loaded shows at once", async () => {
    const one = vi.fn(() => Promise.resolve<Loaded>(Hello));
    const two = vi.fn(() => Promise.resolve<Loaded>(Hello));
    const Page = lazyPage<Props>(one);
    lazyPage<Props>(two);
    expect(one).not.toHaveBeenCalled();
    await preloadChunks();
    await preloadChunks();
    expect(one).toHaveBeenCalledTimes(1);
    expect(two).toHaveBeenCalledTimes(1);
    show(Page);
    // In the very first render: no loading view in between.
    expect(screen.getByText("Hello owner")).toBeInTheDocument();
    expect(one).toHaveBeenCalledTimes(1);
  });

  it("forgets a failed preload: the page loads when it is opened", async () => {
    const load = vi
      .fn<() => Promise<Loaded>>()
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValue(Hello);
    const next = vi.fn(() => Promise.resolve<Loaded>(Hello));
    const Page = lazyPage<Props>(load);
    lazyPage<Props>(next);
    await preloadChunks();
    expect(load).toHaveBeenCalledTimes(1);
    expect(next).toHaveBeenCalledTimes(1);
    show(Page);
    expect(await screen.findByText("Hello owner")).toBeInTheDocument();
    expect(load).toHaveBeenCalledTimes(2);
  });
});
