# A standard WinForms message loop records only synthetic test interactions.
Add-Type -ReferencedAssemblies System.Windows.Forms,System.Drawing,System.Web.Extensions -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Drawing;
using System.IO;
using System.Text;
using System.Web.Script.Serialization;
using System.Windows.Forms;

public static class OpsCairnRdpBrowserFixture
{
    private static readonly string Root = Path.Combine(
        Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData),
        "OpsCairn-RDP-QA-20261113");
    private static readonly string Events = Path.Combine(Root, "events.jsonl");
    private static readonly JavaScriptSerializer Json = new JavaScriptSerializer();

    private static void Record(string kind, Dictionary<string, object> fields)
    {
        fields["kind"] = kind;
        fields["utc"] = DateTime.UtcNow.ToString("o");
        File.AppendAllText(Events, Json.Serialize(fields) + "\n", new UTF8Encoding(false));
    }

    public static void Run()
    {
        Directory.CreateDirectory(Root);
        File.Delete(Events);
        File.Delete(Path.Combine(Root, "close"));
        string previousText = Clipboard.ContainsText() ? Clipboard.GetText() : null;
        Application.EnableVisualStyles();
        using (Form form = new Form())
        using (Timer timer = new Timer())
        {
            form.Text = "OpsCairn RDP browser verification - synthetic data";
            form.ClientSize = new Size(1280, 800);
            form.WindowState = FormWindowState.Maximized;
            form.TopMost = true;
            form.KeyPreview = true;
            form.BackColor = Color.FromArgb(245, 247, 250);
            form.Font = new Font("Segoe UI", 13);

            Label title = new Label();
            title.Text = "OpsCairn real RDP interaction verification";
            title.SetBounds(40, 20, 1000, 40);
            form.Controls.Add(title);

            TextBox input = new TextBox();
            input.Multiline = true;
            input.ImeMode = ImeMode.Disable;
            input.SetBounds(40, 70, 1120, 90);
            input.Anchor = AnchorStyles.Top | AnchorStyles.Left | AnchorStyles.Right;
            form.Controls.Add(input);

            Button mouse = new Button();
            mouse.Text = "Mouse click target";
            mouse.SetBounds(40, 180, 200, 52);
            mouse.MouseDown += delegate(object sender, MouseEventArgs e)
            {
                Record("mouse", new Dictionary<string, object> {
                    {"button", e.Button.ToString()}, {"x", e.X}, {"y", e.Y}});
            };
            mouse.Click += delegate
            {
                Record("click", new Dictionary<string, object> {{"target", "mouse-button"}});
                input.Focus();
            };
            form.Controls.Add(mouse);

            Button copy = new Button();
            copy.Text = "Set remote clipboard";
            copy.SetBounds(260, 180, 220, 52);
            copy.Click += delegate
            {
                Clipboard.SetText("OPSCQA-REMOTE-CLIPBOARD-20261113");
                Record("clipboard-set", new Dictionary<string, object> {{"synthetic", true}});
            };
            form.Controls.Add(copy);

            Button paste = new Button();
            paste.Text = "Check browser clipboard";
            paste.SetBounds(500, 180, 250, 52);
            paste.Click += delegate
            {
                Record("clipboard-check", new Dictionary<string, object> {
                    {"matches", Clipboard.GetText() == "OPSCQA-BROWSER-CLIPBOARD-20261113"}});
            };
            form.Controls.Add(paste);

            Button owner = new Button();
            owner.Text = "Check personal space";
            owner.SetBounds(40, 340, 250, 52);
            owner.Click += delegate
            {
                try
                {
                    string drive = @"\\tsclient\OpsCairn";
                    bool a = File.Exists(Path.Combine(drive, "only-user-a.txt"));
                    bool b = File.Exists(Path.Combine(drive, "only-user-b.txt"));
                    bool written = false;
                    if (a != b)
                    {
                        string source = Path.Combine(drive, a ? "only-user-a.txt" : "only-user-b.txt");
                        string text = File.ReadAllText(source);
                        string expected = "synthetic-browser-owner-" + (a ? "a" : "b");
                        if (text == expected)
                        {
                            File.WriteAllText(Path.Combine(drive, "browser-writeback.txt"), text, new UTF8Encoding(false));
                            written = true;
                        }
                    }
                    Record("owner", new Dictionary<string, object> {
                        {"a", a}, {"b", b}, {"written", written}});
                }
                catch (UnauthorizedAccessException)
                {
                    Record("owner", new Dictionary<string, object> {{"unavailable", true}});
                }
                catch (IOException)
                {
                    Record("owner", new Dictionary<string, object> {{"unavailable", true}});
                }
            };
            form.Controls.Add(owner);

            Label size = new Label();
            size.SetBounds(40, 260, 1100, 60);
            form.Controls.Add(size);
            form.Resize += delegate
            {
                Rectangle screen = Screen.FromControl(form).Bounds;
                size.Text = "Remote screen: " + screen.Width + " x " + screen.Height;
                Record("resize", new Dictionary<string, object> {
                    {"width", screen.Width}, {"height", screen.Height}});
            };
            form.KeyDown += delegate(object sender, KeyEventArgs e)
            {
                Record("key", new Dictionary<string, object> {
                    {"code", e.KeyCode.ToString()}, {"modifiers", e.Modifiers.ToString()},
                    {"text_focus", input.Focused}});
            };
            input.TextChanged += delegate
            {
                Record("text", new Dictionary<string, object> {
                    {"keyboard_matches", input.Text == "OPSCQA-Keyboard-20261113"},
                    {"length", input.Text.Length}});
            };
            form.Shown += delegate
            {
                Clipboard.SetText("OPSCQA-INITIAL-CLIPBOARD-20261113");
                input.Focus();
                Rectangle screen = Screen.FromControl(form).Bounds;
                Point origin = form.PointToScreen(Point.Empty);
                Record("ready", new Dictionary<string, object> {
                    {"width", screen.Width}, {"height", screen.Height},
                    {"client_x", origin.X}, {"client_y", origin.Y}});
            };
            form.FormClosed += delegate
            {
                timer.Stop();
                if (Clipboard.ContainsText() && Clipboard.GetText().StartsWith("OPSCQA-"))
                {
                    if (previousText != null) Clipboard.SetText(previousText);
                    else Clipboard.Clear();
                }
                Record("closed", new Dictionary<string, object> {{"text_restore_attempted", true}});
            };
            timer.Interval = 200;
            timer.Tick += delegate
            {
                if (File.Exists(Path.Combine(Root, "close"))) form.Close();
            };
            timer.Start();
            Application.Run(form);
        }
    }
}
'@
[OpsCairnRdpBrowserFixture]::Run()
