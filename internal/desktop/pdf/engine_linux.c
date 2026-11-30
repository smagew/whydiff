//go:build linux

// The Linux print engine: a WebKitGTK web view the helper process owns, printed to a PDF file
// with no dialog. GTK is single-threaded: calls from Go hop onto the GTK main loop with
// g_idle_add.

#include <stdlib.h>
#include <string.h>
#include <gtk/gtk.h>
#include <webkit2/webkit2.h>
#include "_cgo_export.h"

static GtkWidget *win;
static WebKitWebView *web;

static void emit(const char *kind, const char *data) {
	wdxEvent((char *)kind, (char *)(data ? data : ""));
}

static void on_load_changed(WebKitWebView *v, WebKitLoadEvent e, gpointer u) {
	if (e == WEBKIT_LOAD_FINISHED) emit("loaded", NULL);
}

static gboolean on_load_failed(WebKitWebView *v, WebKitLoadEvent e, gchar *uri, GError *err, gpointer u) {
	emit("loadfailed", err ? err->message : uri);
	return FALSE;
}

static void on_crashed(WebKitWebView *v, gpointer u) {
	emit("crashed", "the web process ended");
}

static void on_message(WebKitUserContentManager *m, WebKitJavascriptResult *r, gpointer u) {
	JSCValue *v = webkit_javascript_result_get_js_value(r);
	char *s = jsc_value_to_string(v);
	emit("message", s);
	g_free(s);
}

int wdxInit(int w, int h) {
	if (!gtk_init_check(NULL, NULL)) return 0;
	WebKitUserContentManager *ucm = webkit_user_content_manager_new();
	g_signal_connect(ucm, "script-message-received::wdx", G_CALLBACK(on_message), NULL);
	webkit_user_content_manager_register_script_message_handler(ucm, "wdx");
	web = WEBKIT_WEB_VIEW(webkit_web_view_new_with_user_content_manager(ucm));
	// The light palette and the diagram ink are partly CSS backgrounds.
	webkit_settings_set_print_backgrounds(webkit_web_view_get_settings(web), TRUE);
	g_signal_connect(web, "load-changed", G_CALLBACK(on_load_changed), NULL);
	g_signal_connect(web, "load-failed", G_CALLBACK(on_load_failed), NULL);
	g_signal_connect(web, "web-process-crashed", G_CALLBACK(on_crashed), NULL);
	// GtkOffscreenWindow: GTK's own window for rendering widgets that are never shown. It is
	// mapped as far as WebKit is concerned, so timers and animation frames run (mermaid draws).
	win = gtk_offscreen_window_new();
	gtk_window_set_default_size(GTK_WINDOW(win), w, h);
	gtk_widget_set_size_request(GTK_WIDGET(web), w, h);
	gtk_container_add(GTK_CONTAINER(win), GTK_WIDGET(web));
	gtk_widget_show_all(win);
	return 1;
}

void wdxRun(void) {
	gtk_main();
}

static gboolean do_load(gpointer p) {
	webkit_web_view_load_uri(web, (const char *)p);
	g_free(p);
	return G_SOURCE_REMOVE;
}

void wdxLoad(const char *url) {
	g_idle_add(do_load, g_strdup(url));
}

static gboolean do_eval(gpointer p) {
	webkit_web_view_run_javascript(web, (const char *)p, NULL, NULL, NULL);
	g_free(p);
	return G_SOURCE_REMOVE;
}

void wdxEval(const char *js) {
	g_idle_add(do_eval, g_strdup(js));
}

static gboolean print_failed;

static void on_print_failed(WebKitPrintOperation *op, GError *err, gpointer u) {
	print_failed = TRUE;
	emit("printfailed", err ? err->message : "WebKitGTK could not print");
}

static void on_print_finished(WebKitPrintOperation *op, gpointer u) {
	if (!print_failed) emit("printed", NULL);
	g_object_unref(op);
}

// do_print prints to path: A4 portrait, 0.4in margins. The file goes through GTK's "Print to
// File" printer, which webkit_print_operation_print finds by name — a translated name, so it is
// looked up in GTK's own catalog (gtk30) to match in every locale.
static gboolean do_print(gpointer p) {
	char *path = (char *)p;
	GError *err = NULL;
	char *uri = g_filename_to_uri(path, NULL, &err);
	g_free(path);
	if (!uri) {
		emit("printfailed", err ? err->message : "bad output path");
		if (err) g_error_free(err);
		return G_SOURCE_REMOVE;
	}
	GtkPrintSettings *s = gtk_print_settings_new();
	gtk_print_settings_set_printer(s, g_dgettext("gtk30", "Print to File"));
	gtk_print_settings_set(s, GTK_PRINT_SETTINGS_OUTPUT_FILE_FORMAT, "pdf");
	gtk_print_settings_set(s, GTK_PRINT_SETTINGS_OUTPUT_URI, uri);
	g_free(uri);
	GtkPageSetup *ps = gtk_page_setup_new();
	GtkPaperSize *a4 = gtk_paper_size_new(GTK_PAPER_NAME_A4);
	gtk_page_setup_set_paper_size(ps, a4);
	gtk_paper_size_free(a4);
	gtk_page_setup_set_orientation(ps, GTK_PAGE_ORIENTATION_PORTRAIT);
	gtk_page_setup_set_top_margin(ps, 0.4, GTK_UNIT_INCH);
	gtk_page_setup_set_bottom_margin(ps, 0.4, GTK_UNIT_INCH);
	gtk_page_setup_set_left_margin(ps, 0.4, GTK_UNIT_INCH);
	gtk_page_setup_set_right_margin(ps, 0.4, GTK_UNIT_INCH);
	WebKitPrintOperation *op = webkit_print_operation_new(web);
	webkit_print_operation_set_print_settings(op, s);
	webkit_print_operation_set_page_setup(op, ps);
	g_object_unref(s);
	g_object_unref(ps);
	print_failed = FALSE;
	g_signal_connect(op, "failed", G_CALLBACK(on_print_failed), NULL);
	g_signal_connect(op, "finished", G_CALLBACK(on_print_finished), NULL);
	webkit_print_operation_print(op);
	return G_SOURCE_REMOVE;
}

void wdxPrint(const char *path) {
	g_idle_add(do_print, g_strdup(path));
}
